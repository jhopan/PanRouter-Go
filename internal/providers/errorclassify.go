package providers

import (
	"math"
	"net/http"
	"strings"
	"time"
)

// ErrorRule classifies an upstream error by text match or status code.
// Checked top-to-bottom: text rules first, then status rules.
type ErrorRule struct {
	Text       string // substring match (case-insensitive); empty means not text-based
	Status     int    // HTTP status code match; 0 means not status-based
	CooldownMs int    // fixed cooldown duration; 0 means use exponential backoff
	Backoff    bool   // true = use exponential backoff (rate limit)
	// Provider scopes a text rule to one canonical provider id; empty applies
	// to every provider.
	Provider string
	// Quota marks an error that means the account's credit/billing budget is
	// spent. These do NOT clear on a short timer, so they get a long cooldown
	// and are surfaced as a distinct status instead of a transient blip.
	Quota bool

	// ── Verdicts that are not cooldowns ──────────────────────────────────────
	//
	// Banned: the provider banned the ACCOUNT ("Your account has been restricted
	// due to unusual activity"). There is no reset to wait for, so the account is
	// parked for BannedAccountCooldown — retrying it every few hours is both
	// pointless and more of the automation pattern the ban was issued for.
	Banned bool
	// Fatal: the REQUEST can never succeed (a malformed request, or a prompt past
	// the model's context window). Nothing is wrong with the account, so it must
	// not be locked and the router must not walk the pool — the same request fails
	// on every account, and locking each one in turn is how a single bad request
	// parked a whole pool.
	Fatal bool
	// RequestRejected and RequestTooLarge name why a Fatal verdict was fatal, so
	// the client gets the real cause instead of a generic refusal.
	RequestRejected bool
	RequestTooLarge bool
}

// BackoffConfig controls exponential backoff scaling.
var BackoffConfig = struct {
	BaseMs   int
	MaxMs    int
	MaxLevel int
}{
	BaseMs:   2000,          // 2 seconds base
	MaxMs:    5 * 60 * 1000, // 5 minutes cap
	MaxLevel: 15,
}

// TransientCooldownMs is the default cooldown for unmatched/unknown errors.
const TransientCooldownMs = 30 * 1000 // 30 seconds

// IsCodeBuddyLane reports whether a provider id (or alias) is one of the two
// CodeBuddy gateways. They share a refusal vocabulary that keys on numeric codes
// (11140/11128/11115), which is why their callers classify against the body.
func IsCodeBuddyLane(provider string) bool {
	switch ResolveAlias(provider) {
	case "codebuddy-intl", "codebuddy-cn":
		return true
	default:
		return false
	}
}

// minimaxPlanBlock is the flat park for a spent MiniMax Code plan
// (errorConfig.js:128-129). It is not a burst limit: the 24h keeps the account out
// for the rest of the working day, and the usage tracker overwrites the entry the
// moment the plan refills.
const minimaxPlanBlock = 24 * time.Hour

// MaxOutputCapFor returns a lane's hard request-side output cap: the largest
// max_tokens the endpoint accepts, or 0 when it accepts what the client asks.
//
// Agnes AI answers HTTP 400 "max_tokens exceeds the limit of 4096" above its cap, so
// the request is clamped before it is sent (upstream paramSupport STRIP_RULES
// `{ provider: "agnes", maxOutputCap: 4096 }`). The model's advertised ceiling is a
// different number and stays in the catalogue.
func MaxOutputCapFor(provider string) int {
	switch ResolveAlias(provider) {
	case "agnes":
		return 4096
	default:
		return 0
	}
}

// IsMinimaxCodeLane reports whether a provider id (or alias) is one of the two
// MiniMax Code regions. Their plan window refuses every model on the account, so the
// router keeps a per-connection block for them (minimaxCapCache).
func IsMinimaxCodeLane(provider string) bool {
	switch ResolveAlias(provider) {
	case "minimax-code", "minimax-code-global":
		return true
	default:
		return false
	}
}

// BannedAccountCooldown is how long a provider-banned account stays out of
// rotation (upstream BANNED_ACCOUNT_COOLDOWN_MS, errorConfig.js:53). A ban is not
// a cooldown: the provider lifts it when it lifts it, and a shorter retry timer
// would only re-dial the banned account — the automation pattern that earned the
// ban. Thirty days is chosen so a manually appealed account returns on its own
// long before the park lapses.
const BannedAccountCooldown = 30 * 24 * time.Hour

// cooldown durations (ms) used by ERROR_RULES
const (
	cooldownLong     = 2 * 60 * 1000  // 2 minutes
	cooldownShort    = 5 * 1000       // 5 seconds
	cooldownAuthDead = 60 * 60 * 1000 // 1 hour

	// cooldownBannedAccount parks a deepseek-web account whose credential the
	// site refuses (40012 USER_IS_BANNED). The ban names the account, not a
	// model and not a transient condition: the generic 2-minute 403 rule
	// would re-pick the punished account every two minutes, and each attempt
	// is another request the site is actively penalizing.
	cooldownBannedAccount = 24 * 60 * 60 * 1000

	// cooldownAddressRefused is the pause for a deepseek-web address-level
	// refusal (40029 IP_ACCESS_RESTRICTED). The account is fine; the egress
	// is not, so the account waits out a short window instead of absorbing
	// every turn the same address is refused on.
	cooldownAddressRefused = 30 * 60 * 1000

	// cooldownCloudflareIPBlock is the pause for Cloudflare error 1015 ("You are
	// being rate limited") — upstream errorConfig.js:99-100. The egress IP is
	// blocked for minutes-to-hours, so the connection steps aside for an hour and
	// the rotation picks another account, whose relay exits from another address.
	cooldownCloudflareIPBlock = 60 * 60 * 1000

	// QuotaExhaustedCooldownMs is how long an account is parked after the
	// upstream reports its credit/quota budget is spent. Ported from the
	// upstream classify429 helper (QUOTA_EXHAUSTED_COOLDOWN_MS): a rate limit
	// clears in a minute, but "insufficient balance" will not fix itself in 30
	// seconds — retrying that often just burns a guaranteed-failed upstream
	// call and keeps the dashboard showing a false recovery.
	QuotaExhaustedCooldownMs = 60 * 60 * 1000 // 1 hour
)

// ErrorRules is the ordered list of error classification rules, matching Next.js ERROR_RULES.
// Checked top-to-bottom: text rules first (by order), then status rules.
var ErrorRules = []ErrorRule{
	// ── CodeBuddy Intl gateway blocks (open-sse/config/errorConfig.js:153-174) ──
	// Provider-scoped and FIRST in the table, because the bodies overlap: 11140
	// arrives with msg:"request illegal" AND the restriction sentence in
	// displayMsg, and 11128 is spelled the same. A generic row further down would
	// swallow the verdict — a banned account earned a 2s backoff that way, and
	// being re-dialled every two seconds is the automation pattern that earned the
	// ban.
	//
	// 11140 / "unusual activity" / "restricted due to" = the ACCOUNT is banned.
	// No reset to wait for, so the caller parks it for BannedAccountCooldown.
	{Provider: "codebuddy-intl", Text: "11140", Banned: true},
	{Provider: "codebuddy-intl", Text: "unusual activity", Banned: true},
	{Provider: "codebuddy-intl", Text: "restricted due to", Banned: true},
	{Provider: "codebuddy-intl", Text: "账号存在异常行为", Banned: true},
	{Provider: "codebuddy-intl", Text: "帳號存在異常行為", Banned: true},
	{Provider: "codebuddy-cn", Text: "11140", Banned: true},
	{Provider: "codebuddy-cn", Text: "unusual activity", Banned: true},
	{Provider: "codebuddy-cn", Text: "restricted due to", Banned: true},
	{Provider: "codebuddy-cn", Text: "账号存在异常行为", Banned: true},
	{Provider: "codebuddy-cn", Text: "帳號存在異常行為", Banned: true},
	// 11128 "request illegal" is channel verification refusing the REQUEST: the
	// account is fine, the shape is not. Escalating a backoff on it parked a
	// healthy account for 1800s, so the verdict is fatal — surfaced, never locked.
	{Provider: "codebuddy-intl", Text: "11128", Fatal: true, RequestRejected: true},
	// "request illegal" with NO code is the ban state before 11140 is confirmed:
	// the account is flagged and refusing everything.
	{Provider: "codebuddy-intl", Text: "request illegal", Banned: true},
	// "conversation id missing" stays a per-request backoff: the gateway throttles
	// the caller over it, but nothing about the account is wrong.
	{Provider: "codebuddy-intl", Text: "conversation id missing", Backoff: true},
	// 11115: the PROMPT is past the model's context window. Nothing is wrong with
	// the account, and the same prompt fails on every account — locking each in
	// turn is how one oversized request walked an 18-account pool.
	{Provider: "codebuddy-intl", Text: "11115", Fatal: true, RequestTooLarge: true},
	{Provider: "codebuddy-intl", Text: "prompt is too long", Fatal: true, RequestTooLarge: true},
	{Provider: "codebuddy-intl", Text: "content too long", Fatal: true, RequestTooLarge: true},
	{Provider: "codebuddy-intl", Text: "内容过长", Fatal: true, RequestTooLarge: true},
	{Provider: "codebuddy-intl", Text: "內容過長", Fatal: true, RequestTooLarge: true},

	{Text: "11158", CooldownMs: cooldownLong},
	{Text: "model_not_in_plan", CooldownMs: cooldownLong},
	{Text: "当前账号类型暂不支持该模型", CooldownMs: cooldownLong},
	{Text: "14018", CooldownMs: cooldownLong},
	{Text: "额度已用尽", CooldownMs: cooldownLong},
	{Text: "11140", CooldownMs: cooldownAddressRefused},
	{Text: "account has been restricted due to unusual activity", CooldownMs: cooldownAddressRefused},
	{Text: "账号存在异常行为", CooldownMs: cooldownAddressRefused},
	// ── Agnes AI daily text quota (2026-11-06 field body) ──
	// "You have used up today's text quota and are now limited to 1 request every 3
	// minutes." The body also carries code "rate_limit_exceeded", which the generic
	// row below reads as a 5-second burst — and Agnes also emits that code for a
	// genuine per-minute burst. The spent-quota wording is what tells them apart, so
	// its row must come first.
	{Provider: "agnes", Text: "used up today", CooldownMs: QuotaExhaustedCooldownMs, Quota: true},
	// Agnes free-user per-relay rate limit (distinct from daily quota and generic
	// 429 burst). Fixed 15-minute cooldown matching the WARP relay cooldown service.
	{Provider: "agnes", Text: "rate limit for free users", CooldownMs: 15 * 60 * 1000},
	{Provider: "agnes", Text: "free_user_rate_limit", CooldownMs: 15 * 60 * 1000},
	// Agnes 20 RPM burst throttle stays a flat 5s cooldown (no multi-minute escalation).
	{Provider: "agnes", Text: "rate limit", CooldownMs: cooldownShort},
	{Provider: "agnes", Text: "too many requests", CooldownMs: cooldownShort},

	// ── MiniMax Code plan exhaustion (open-sse/config/errorConfig.js:120-129) ──
	// "usage limit reached: insufficient balance (1008)" means the M Plan window or
	// the credit balance is spent. The window does announce a reset, but the
	// operator asked for a flat 24-hour block: a plan that ran out while 470k tokens
	// of conversation were being sent is not worth retrying in a few hours, and each
	// retry is a real request. Provider-scoped on purpose — another provider's
	// "insufficient balance" keeps the shorter generic quota cooldown.
	{Provider: "minimax-code", Text: "insufficient balance", CooldownMs: int(minimaxPlanBlock / time.Millisecond), Quota: true},
	{Provider: "minimax-code-global", Text: "insufficient balance", CooldownMs: int(minimaxPlanBlock / time.Millisecond), Quota: true},

	// --- free-pi's own codes (checked before the shared quota wording) ---
	// These are exact CODE values, and each one carries its own fixed cooldown
	// (hungkevin/free-pi-cli-proxy server.mjs:1057-1120): the hourly cap clears
	// at the hour boundary, and the daily allowance does not clear until 00:00.
	//
	// They must come BEFORE the shared quota-wording rows below: free-pi's
	// daily-allowance body is
	//   {"error":{"code":"insufficient_quota","message":"You exceeded your current quota."}}
	// and that MESSAGE is the same wording Google's 403 quota refusal uses
	// ("exceeded your current quota"). The generic row answered it with the flat
	// one-hour quota cooldown, so free-pi's own taxonomy lost its two-minute
	// cooldown and the account was parked for an hour instead.
	//
	// A code is more specific than prose, which is the same reason these rows
	// sit above the wording rows.
	{Text: "rate_limit_exceeded", CooldownMs: cooldownShort},
	{Text: "creditlimitexceeded", CooldownMs: cooldownLong},
	{Text: "insufficient_quota", CooldownMs: cooldownLong},
	{Text: "billing_error", CooldownMs: cooldownLong},
	{Text: "budgetlimiterror", CooldownMs: cooldownLong},
	{Text: "gousagelimiterror", CooldownMs: cooldownLong},
	{Text: "free_pi_token_expired", CooldownMs: cooldownAuthDead},

	// --- Quota / credit exhaustion (checked before generic rules) ---
	// A spent budget is not a transient throttle: give it the long cooldown
	// instead of the 30s transient default. Without this, "insufficient
	// balance" heals itself every 30 seconds and the dashboard keeps
	// claiming a guaranteed-failing account is connected.
	{Text: "insufficient balance", CooldownMs: QuotaExhaustedCooldownMs, Quota: true},
	{Text: "insufficient credit", CooldownMs: QuotaExhaustedCooldownMs, Quota: true},
	{Text: "credits exhausted", CooldownMs: QuotaExhaustedCooldownMs, Quota: true},
	{Text: "credit exhausted", CooldownMs: QuotaExhaustedCooldownMs, Quota: true},
	{Text: "no remaining credits", CooldownMs: QuotaExhaustedCooldownMs, Quota: true},
	{Text: "quota exceeded", CooldownMs: QuotaExhaustedCooldownMs, Quota: true},
	{Text: "insufficient quota", CooldownMs: QuotaExhaustedCooldownMs, Quota: true},
	{Text: "monthly limit", CooldownMs: QuotaExhaustedCooldownMs, Quota: true},
	{Text: "frequency limit", CooldownMs: QuotaExhaustedCooldownMs, Quota: true},
	// Google/Gemini/Antigravity spent-quota wording. Both spellings, because the
	// body carries `RESOURCE_EXHAUSTED` as a field value and the message spells it
	// out in words.
	{Text: "resource_exhausted", CooldownMs: QuotaExhaustedCooldownMs, Quota: true},
	{Text: "resource has been exhausted", CooldownMs: QuotaExhaustedCooldownMs, Quota: true},
	{Text: "individual quota", CooldownMs: QuotaExhaustedCooldownMs, Quota: true},
	{Text: "exceeded your current quota", CooldownMs: QuotaExhaustedCooldownMs, Quota: true},
	{Text: "payment required", CooldownMs: QuotaExhaustedCooldownMs, Quota: true},
	// TokenHarbor's free tier answers 429 with "You've used this period's free
	// allowance. Your next rolling 7-day period starts on ...". The status
	// alone reads as a throttle, so it only ever earned a 2s→5min backoff and
	// the spent account was re-dialled all window. The allowance is spent for
	// days, which is what this cooldown family is for.
	{Text: "free allowance", CooldownMs: QuotaExhaustedCooldownMs, Quota: true},
	// TokenHarbor stopped rolling some free accounts and now answers 429
	// `free_tier_limit_reached` ("Free allowance isn't available for this
	// account at the moment..."). Classify as quota regardless of message edits.
	{Provider: "tokenharbor", Text: "free_tier_limit_reached", CooldownMs: QuotaExhaustedCooldownMs, Quota: true},
	// Kiro's monthly cap refuses EVERY model on the account, and its body names
	// no reset of its own — the account comes back at nextDateReset. Classifying
	// it quota-class is what lets the park read that date from the usage API and
	// what keeps the backoff ladder out of it (upstream auth.js `kiroMonthly`,
	// which is also the flag that marks the cap cache).
	{Provider: "kiro", Text: "monthly_request_count", CooldownMs: QuotaExhaustedCooldownMs, Quota: true},
	{Provider: "kiro", Text: "you have reached the limit", CooldownMs: QuotaExhaustedCooldownMs, Quota: true},

	// --- Text-based rules (checked first, order = priority) ---
	// Intl gateway blocks affect the account/IP, so let the connection back
	// off (upstream 3b137aa6): without a provider-scoped rule the messages
	// fall through to the request-scoped 4xx path and the connection gets
	// zero cooldown while its backoff level never moves.
	// DeepSeek web account-level refusals both arrive as 403, and they are
	// not the same verdict. A ban ("refused this account") is the account
	// itself; an address refusal ("refused this address") is the egress, and
	// the account should be tried from another address rather than parked
	// forever. The generic 403 rule cannot tell them apart.
	{Provider: "deepseek-web", Text: "refused this account", CooldownMs: cooldownBannedAccount},
	{Provider: "deepseek-web", Text: "refused this address", CooldownMs: cooldownAddressRefused},
	// Google permanently disables Antigravity / Gemini OAuth accounts for ToS
	// violations or account suspension; park for BannedAccountCooldown so
	// forceFallback and rotation never re-dial them.
	{Provider: "antigravity", Text: "disabled in this account for violation", Banned: true},
	{Provider: "antigravity", Text: "account suspended", Banned: true},
	{Provider: "antigravity", Text: "account has been suspended", Banned: true},
	{Provider: "antigravity", Text: "account has been disabled", Banned: true},
	{Provider: "antigravity", Text: "account has been deactivated", Banned: true},
	{Provider: "antigravity", Text: "account_deactivated", Banned: true},
	{Provider: "gemini", Text: "disabled in this account for violation", Banned: true},
	{Provider: "gemini", Text: "account suspended", Banned: true},
	{Provider: "gemini", Text: "account has been suspended", Banned: true},
	{Provider: "gemini", Text: "account has been disabled", Banned: true},
	{Provider: "gemini", Text: "account has been deactivated", Banned: true},
	{Provider: "gemini", Text: "account_deactivated", Banned: true},
	{Provider: "gemini-cli", Text: "disabled in this account for violation", Banned: true},
	{Provider: "gemini-cli", Text: "account suspended", Banned: true},
	{Provider: "gemini-cli", Text: "account has been suspended", Banned: true},
	{Provider: "gemini-cli", Text: "account has been disabled", Banned: true},
	{Provider: "gemini-cli", Text: "account has been deactivated", Banned: true},
	{Provider: "gemini-cli", Text: "account_deactivated", Banned: true},
	// Google Cloud Code verification gates (`VALIDATION_REQUIRED`,
	// `RESTRICTED_AGE`): not a transient 2-minute 403, and retrying every two
	// minutes keeps tripping the checkpoint (PanRouter errorConfig.js:147-148,
	// 9router PR #5688). Park for 24 hours; check-release lifts it once verified.
	{Provider: "antigravity", Text: "validation_required", CooldownMs: cooldownBannedAccount},
	{Provider: "antigravity", Text: "verify your account to continue", CooldownMs: cooldownBannedAccount},
	{Provider: "antigravity", Text: "restricted_age", CooldownMs: cooldownBannedAccount},
	// tos_violation is deliberately NOT a standalone 24h rule: a bare
	// tos_violation (another provider's refusal, or a user prompt echoed
	// into an error) must not park a healthy connection. The real Google
	// ban carries the "disabled in this account" sentence above plus the
	// cloudcode-pa domain, which is what parks the account for 24h.
	//
	// Antigravity names transient faults in the BODY, not in the status:
	// upstream's executor retries on ANTIGRAVITY_TRANSIENT_ERROR_PATTERNS
	// regardless of the code (open-sse/executors/antigravity.js:26-42,
	// isTransientAntigravityError:545-549), so "high traffic" or an agent
	// turn that Google terminated arrives as a plain 400 and, without these
	// rows, would be classified request-scoped and surfaced to the client
	// without trying another account. Provider-scoped on purpose: the
	// identical words in another lane's body ("timeout", "capacity") are not
	// evidence that its fault is transient, and widening a shared rule would
	// re-classify every provider's 4xx. The 429 rows below are untouched, so
	// a rate limit keeps its own semantics (CodeBuddy's 429 never rotates —
	// stopsRotationOnRateLimit).
	{Provider: "antigravity", Text: "high traffic", Backoff: true},
	{Provider: "antigravity", Text: "agent execution terminated due to error", Backoff: true},
	{Provider: "antigravity", Text: "agent terminated due to error", Backoff: true},
	{Provider: "antigravity", Text: "temporarily unavailable", Backoff: true},
	{Provider: "antigravity", Text: "timeout", Backoff: true},
	{Provider: "antigravity", Text: "stream ended", Backoff: true},
	{Provider: "antigravity", Text: "stream closed", Backoff: true},
	{Provider: "antigravity", Text: "stream terminated", Backoff: true},
	{Provider: "antigravity", Text: "stream interrupted", Backoff: true},
	{Provider: "antigravity", Text: "empty response", Backoff: true},

	// ── Cloudflare IP-level block (upstream errorConfig.js:93-104) ──────────
	// Error 1015 ("You are being rate limited") is not the provider saying slow
	// down: Cloudflare has blocked the EGRESS IP — the relay or the box this
	// gateway runs on — for minutes to hours, and it does not clear on its own in
	// seconds. The generic "rate limit" row below reads it as a burst and backs
	// off 2s→5min, so the same blocked IP was re-dialled every few seconds for
	// the whole block. A flat hour parks the connection instead, which is what
	// lets the router fall to another account (different relay, different egress
	// IP) rather than hammering the blocked one.
	//
	// These rows must stay ABOVE both the generic "rate limit" backoff and the
	// HTML row below, because a 1015 body is an HTML page and its own sentence
	// also contains "rate limited".
	{Text: "you are being rate limited", CooldownMs: cooldownCloudflareIPBlock},
	{Text: "error 1015", CooldownMs: cooldownCloudflareIPBlock},
	// An HTML error page instead of a body (Cloudflare's managed challenge, a
	// Render cold start) is infra-level and transient: the origin is not awake or
	// wants a browser re-check, and the same request usually succeeds on retry.
	// Short cooldown on purpose — it is not an account verdict.
	{Text: "<!doctype html", CooldownMs: cooldownShort},

	// ── Free-window refusals (upstream QUOTA_EXHAUSTED_SIGNALS) ────────────
	// A provider that meters a free tier names the spent WINDOW rather than the
	// account ("daily limit exceeded", "weekly quota reached"), and those wordings
	// contain neither "quota exceeded" nor "insufficient" — so without these rows
	// the refusal falls through to the generic 429 backoff, the ladder climbs
	// 2s→5min, and the empty account is re-dialled all day instead of being
	// skipped. Classifying them as quota is what lets the park reach the
	// provider's calendar (retry_after.go cooldownSecFor) rather than hand the
	// account back mid-window.
	//
	// Cloudflare Workers AI is what prompted this: its free allocation is a
	// calendar day and its 429 states the daily cap, with no code of its own.
	//
	// Placed after the explicit code rows above on purpose — an exact provider
	// code is more specific than prose, and free-pi's own taxonomy keeps its
	// fixed cooldown for `{"code":"insufficient_quota"}`.
	{Text: "daily free limit reached", CooldownMs: QuotaExhaustedCooldownMs, Quota: true},
	{Text: "inference_cap_error", CooldownMs: QuotaExhaustedCooldownMs, Quota: true},
	{Text: "daily limit", CooldownMs: QuotaExhaustedCooldownMs, Quota: true},
	{Text: "daily quota", CooldownMs: QuotaExhaustedCooldownMs, Quota: true},
	{Text: "weekly limit", CooldownMs: QuotaExhaustedCooldownMs, Quota: true},
	{Text: "weekly quota", CooldownMs: QuotaExhaustedCooldownMs, Quota: true},
	{Text: "monthly quota", CooldownMs: QuotaExhaustedCooldownMs, Quota: true},
	{Text: "quota will reset", CooldownMs: QuotaExhaustedCooldownMs, Quota: true},
	{Text: "quota exhausted", CooldownMs: QuotaExhaustedCooldownMs, Quota: true},
	{Text: "free limit reached", CooldownMs: QuotaExhaustedCooldownMs, Quota: true},
	{Text: "usage limit has been reached", CooldownMs: QuotaExhaustedCooldownMs, Quota: true},
	{Text: "individual quota", CooldownMs: QuotaExhaustedCooldownMs, Quota: true},
	{Text: "upgrade your subscription to increase", CooldownMs: QuotaExhaustedCooldownMs, Quota: true},
	{Text: "exceeded your current quota", CooldownMs: QuotaExhaustedCooldownMs, Quota: true},

	{Text: "no credentials", CooldownMs: cooldownLong},
	{Text: "request not allowed", CooldownMs: cooldownShort},
	{Text: "rate limit", Backoff: true},
	{Text: "too many requests", Backoff: true},
	// "credit balance is too low" stays here: it is Anthropic's wording for a
	// spent balance but does not contain "insufficient credit", so the head
	// quota rules above do not match it.
	{Text: "credit balance is too low", CooldownMs: QuotaExhaustedCooldownMs, Quota: true},
	{Text: "capacity", Backoff: true},
	{Text: "overloaded", Backoff: true},

	{Text: "model_capacity_exhausted", Backoff: true},
	{Text: "server is temporarily unavailable", Backoff: true},

	{Text: "11158", CooldownMs: cooldownLong},
	{Text: "model_not_in_plan", CooldownMs: cooldownLong},
	{Text: "当前账号类型暂不支持该模型", CooldownMs: cooldownLong},
	{Text: "14018", CooldownMs: cooldownLong},
	{Text: "额度已用尽", CooldownMs: cooldownLong},
	{Text: "11140", CooldownMs: cooldownAddressRefused},
	{Text: "account has been restricted due to unusual activity", CooldownMs: cooldownAddressRefused},
	{Text: "账号存在异常行为", CooldownMs: cooldownAddressRefused},

	// Antigravity: a 400 is the REQUEST, not the account (Google rejects it before
	// looking at who is asking), so it is fatal — surfaced, never locked. Walking the
	// pool on it parked every account over a payload that can never succeed
	// (open-sse/executors/antigravity.js parseError marks it fatal/requestRejected).
	{Provider: "antigravity", Status: 400, Fatal: true, RequestRejected: true},

	// --- Status-based rules (fallback when text doesn't match) ---
	{Status: 401, CooldownMs: cooldownLong},
	{Status: 402, CooldownMs: cooldownLong},
	{Status: 403, CooldownMs: cooldownLong},
	{Status: 404, CooldownMs: cooldownLong},
	{Status: 429, Backoff: true},
	{Status: 502, Backoff: true},
	{Status: 503, Backoff: true},
	{Status: 504, Backoff: true},
}

// quotaExhaustedPatterns mirror the upstream classify429 QUOTA_EXHAUSTED_PATTERNS
// (plus the credit-balance wording gateways actually return). Matched
// case-insensitively against the error body.
var quotaExhaustedPatterns = []string{
	"monthly limit",
	"monthly quota",
	"per month limit",
	"per-month limit",
	"quota exceeded",
	"exceeded quota",
	"exceed quota",
	"exceeded your current quota",
	"insufficient quota",
	"insufficient balance",
	"insufficient credit",
	"billing cap",
	"credit exhausted",
	"credits exhausted",
	"out of credits",
	"no remaining credit",
	"hard limit",
	"plan limit",
	"resource exhausted",
	// Upstream QUOTA_EXHAUSTED_SIGNALS wordings that name a spent free window.
	// They have to agree with the rule table above, or a body the classifier
	// already called quota would not be written as a quota park
	// (isQuotaExhaustionVerdict reads this list as one of its carriers).
	"daily free limit reached",
	"inference_cap_error",
	"daily limit",
	"daily quota",
	"weekly limit",
	"weekly quota",
	"quota will reset",
	"quota exhausted",
	"free limit reached",
	"usage limit has been reached",
	"individual quota",
	"upgrade your subscription to increase",
	"enable overages",
	"billing required",
	"payment required",
	"balance=0",
	// Agnes AI's daily text quota: "You have used up today's text quota and are now
	// limited to 1 request every 3 minutes." Without the wording the 429 read as a
	// burst and was retried two seconds later, all day (upstream QUOTA_EXHAUSTED_
	// SIGNALS carries `used up today`).
	"used up today",
	// Kiro's monthly cap is `{"message":"You have reached the limit.",
	// "reason":"MONTHLY_REQUEST_COUNT"}` on a 402. Neither word is a quota
	// keyword, so it classified as a plain 402 and the account was re-dialled
	// every two minutes for the rest of the month (upstream
	// open-sse/config/quotaWindows.js:271-279 matches exactly these two
	// spellings, provider-agnostically). Kiro declares a MONTHLY scope and its
	// usage API reports nextDateReset, so the verdict parks the account until
	// the real reset instead of guessing.
	"monthly_request_count",
	"you have reached the limit",
	// Antigravity/Google quota refusals. The generation endpoint answers
	// `429 {"error":{"code":429,"message":"Resource has been exhausted (e.g. check
	// quota).","status":"RESOURCE_EXHAUSTED"}}` — the quota evidence is the STATUS
	// field, with an underscore, so the spaced spelling below never matched and the
	// verdict fell to the burst rule: the account was locked for 2 seconds and
	// re-dialled for the rest of the week. Upstream also parks on "Individual quota
	// reached ... Resets in 74h19m34s", "exceeded your current quota" (403) and
	// "upgrade your subscription to increase".
	"resource_exhausted",
	"individual quota",
	"exceeded your current quota",
	"upgrade your subscription to increase",
	// CodeBuddy words a spent model quota as a frequency limit and states when
	// it resets: "usage exceeds frequency limit ... reset at <timestamp>". It is
	// not a transient throttle, so it belongs with the exhausted budgets rather
	// than the 2-second backoff floor.
	"frequency limit",
}

// IsAgnesFreeUserRateLimit reports whether an Agnes upstream failure is the
// specific free-user rate-limit verdict ("rate limit for free users" /
// "free_user_rate_limit"). Generic 429 bursts, daily quota exhaustion ("used up
// today"), and other provider errors return false.
func IsAgnesFreeUserRateLimit(provider string, status int, errorText string, body []byte) bool {
	if ResolveAlias(provider) != "agnes" {
		return false
	}
	if status != http.StatusTooManyRequests && status != http.StatusForbidden {
		return false
	}
	combined := strings.TrimSpace(errorText)
	if len(body) > 0 {
		if combined == "" {
			combined = string(body)
		} else {
			combined = combined + " " + string(body)
		}
	}
	if combined == "" {
		return false
	}
	if LooksLikeQuotaExhausted(combined) {
		return false
	}
	cls := ClassifyErrorForProvider(status, combined, 0, "agnes")
	if cls.Quota || cls.Banned || cls.Fatal {
		return false
	}
	lower := strings.ToLower(combined)
	return strings.Contains(lower, "rate limit for free users") ||
		strings.Contains(lower, "free_user_rate_limit")
}

// LooksLikeQuotaExhausted reports whether an error body reads as a spent
// credit/quota budget rather than a transient failure. Exposed so the
// dashboard can classify stored errors (which predate any live request) with
// the same vocabulary the request path uses.
func LooksLikeQuotaExhausted(errorText string) bool {
	if errorText == "" {
		return false
	}
	lower := strings.ToLower(errorText)
	for _, pat := range quotaExhaustedPatterns {
		if strings.Contains(lower, pat) {
			return true
		}
	}
	return false
}

// rateLimitPatterns mark a throttle: the account is fine, it is being asked to
// slow down. Kept separate from quota exhaustion because the remedy differs --
// one waits, the other tops up. Matched case-insensitively against the error.
var rateLimitPatterns = []string{
	"rate limit",
	"rate_limit",
	"ratelimit",
	"too many requests",
	"resource_exhausted",
	"resource has been exhausted",
	"requests per minute",
	"rpm limit",
	"tpm limit",
	"tokens per minute",
	"requests per day",
	"rpd limit",
	"429",
}

// permanentFailurePatterns mark errors that will not clear by waiting: the
// credential is rejected, revoked, or points at something gone. Distinct from
// quota (needs money) and throttle (needs time) -- this needs the operator to
// fix the key.
var permanentFailurePatterns = []string{
	"invalid api key",
	"invalid_api_key",
	"invalid key",
	"apikey is invalid",
	"incorrect api key",
	"unauthorized",
	"authentication_error",
	"authentication failed",
	"permission denied",
	"access denied",
	"not authorized",
	"invalid_grant",
	"invalid_token",
	"token expired",
	"token has expired",
	"revoked",
	"no credentials",
	"account suspended",
	"account disabled",
	"not found",
	// Antigravity / Gemini ToS bans never clear by waiting.
	"this service has been disabled in this account",
	"tos_violation",
	"account has been suspended",
	"account has been disabled",
	"account has been deactivated",
	"account_deactivated",
	// Provider-banned accounts (e.g. CodeBuddy 11140) never clear on a timer.
	"banned by the provider",
	"unusual activity",
	"restricted due to",
	"账号存在异常行为",
	"帳號存在異常行為",
}

// LooksLikePermanentFailure reports whether an error means the credential is
// dead rather than temporarily unusable. Used by the dashboard so a rejected
// key is not silently reported as recovered once its cooldown lapses.
func LooksLikePermanentFailure(errorText string) bool {
	if errorText == "" {
		return false
	}
	lower := strings.ToLower(errorText)
	for _, pat := range permanentFailurePatterns {
		if strings.Contains(lower, pat) {
			return true
		}
	}
	return false
}

// throttleWindowPatterns name an explicit short window (per minute, per second,
// rpm/tpm). These are throttles no matter what other words they carry: "quota
// exceeded per minute" is a rate limit, not a spent balance, and telling the
// operator to top up an account that only needs to wait is wrong advice.
var throttleWindowPatterns = []string{
	"per minute",
	"per-minute",
	"per second",
	"per-second",
	"per hour",
	"requests per minute",
	"requests per second",
	"tokens per minute",
	"tokens per second",
	"rpm limit",
	"tpm limit",
	"rps limit",
	"too many requests",
}

// LooksLikeThrottleWindow reports whether an error names a short rolling window
// that resets on its own. The dashboard uses it to keep such a message out of
// the quota-exhausted bucket, whose advice ("top up the account") would be
// wrong. Deliberately NOT applied to the request-path quota cooldown: parking a
// per-minute limit for an hour is wasteful, but mis-parking a real balance
// exhaustion for 30 seconds is worse, and that path already matches the
// narrower rules in ErrorRules.
func LooksLikeThrottleWindow(errorText string) bool {
	if errorText == "" {
		return false
	}
	lower := strings.ToLower(errorText)
	for _, pat := range throttleWindowPatterns {
		if strings.Contains(lower, pat) {
			return true
		}
	}
	return false
}

// LooksLikeRateLimited reports whether an error body reads as a throttle rather
// than a dead account. Mirrors LooksLikeQuotaExhausted for the dashboard's
// stored-error path.
func LooksLikeRateLimited(errorText string) bool {
	if errorText == "" {
		return false
	}
	lower := strings.ToLower(errorText)
	for _, pat := range rateLimitPatterns {
		if strings.Contains(lower, pat) {
			return true
		}
	}
	return false
}

// ModelFitErrorPatterns are the upstream messages that mean "this model cannot
// hold the request", as opposed to "this account cannot serve it". Matched
// case-insensitively against the error body.
//
// The distinction matters inside a combo: an account fault is worth another
// connection, but a prompt that does not fit the model gets the same answer from
// every connection to it, so the only useful move is a member with a bigger
// context window (#338).
var ModelFitErrorPatterns = []string{
	"context_length_exceeded",
	"maximum context length",
	"prompt is too long",
	"reduce the length of the messages",
	"input is too long",
	"too many tokens",
	"context window",
	"exceeds the maximum number of tokens",
	// A text-only model rejects the media an older turn still carries. The
	// trailing turn was text, so the request never registered as a vision
	// request and the history went out verbatim; every connection to this
	// model answers the same way, so like the length patterns above the only
	// useful move is the next member. The quoted spellings both matter: the
	// body is matched raw, so a JSON-encoded message carries the quotes as
	// \" while a plain-text error body carries them bare.
	`unsupported value \"image`,
	`unsupported value "image`,
	"not support image",
	"image input not supported",
	"images are not supported",
}

// ModelFitStatusCodes are the statuses an upstream uses to reject an oversized
// request. A 400 carries it almost everywhere; 413 and 422 are the other two
// spellings seen in the wild, and Zed sends it as a 403. 403 is otherwise the
// account-refusal status, so admitting it here means every 403 is re-checked
// against the body patterns before it can be called a fit failure — a plain
// permission refusal still lands on the generic 403 rule. Gating on the status
// keeps a provider's prose from triggering the classification on an unrelated
// failure.
var ModelFitStatusCodes = map[int]bool{
	http.StatusBadRequest:            true, // 400
	http.StatusRequestEntityTooLarge: true, // 413
	http.StatusUnprocessableEntity:   true, // 422
	http.StatusForbidden:             true, // 403, Zed
}

// IsModelFitError reports whether an upstream failure means the chosen model is
// too small for the request rather than the connection being at fault.
func IsModelFitError(statusCode int, body []byte) bool {
	if !ModelFitStatusCodes[statusCode] || len(body) == 0 {
		return false
	}
	text := strings.ToLower(string(body))
	for _, pattern := range ModelFitErrorPatterns {
		if strings.Contains(text, pattern) {
			return true
		}
	}
	return false
}

// GetQuotaCooldown calculates exponential backoff cooldown for rate limits.
// Level 0 → 2s, Level 1 → 2s, Level 2 → 4s, Level 3 → 8s, ... capped at MaxMs.
func GetQuotaCooldown(backoffLevel int) int {
	level := max(backoffLevel-1, 0)
	cooldown := int(float64(BackoffConfig.BaseMs) * math.Pow(2, float64(level)))
	return min(cooldown, BackoffConfig.MaxMs)
}

// GetEscalatingLockoutCooldown returns the cooldown for the nth consecutive
// account-level lockout (1-based, failureStreak >= 1):
//
//	streak 1 -> 24h, streak 2 -> 48h, streak 3 -> 96h (4 days),
//	streak 4 -> 168h (7 days), streak 5+ -> 336h (14 days).
//
// A streak of 0 (or a reset after a successful probe / manual re-test) means no
// lockout: returns 0.
//
// This replaces the flat cooldownBannedAccount for repeated account-level
// failures: once 24 hours lapse without the operator resolving the account, the
// next failure parks it longer instead of immediately re-dialling a dead
// account and inviting another WAF flag.
func GetEscalatingLockoutCooldown(failureStreak int) time.Duration {
	switch {
	case failureStreak <= 0:
		return 0
	case failureStreak == 1:
		return 24 * time.Hour
	case failureStreak == 2:
		return 48 * time.Hour
	case failureStreak == 3:
		return 96 * time.Hour
	case failureStreak == 4:
		return 168 * time.Hour
	default:
		return 336 * time.Hour
	}
}

// ErrorClassification holds the result of ClassifyError.
type ErrorClassification struct {
	ShouldFallback  bool
	CooldownMs      int
	NewBackoffLevel int // only meaningful when the matched rule has Backoff=true
	// Quota reports whether the rule that matched is a spent-budget verdict
	// (ErrorRule.Quota): the account's credit or quota allowance is gone rather
	// than being briefly throttled. Carried out of the classifier because the
	// caller has to record a different park for it — the quota window itself,
	// which upstream persists as quotaExhaustedUntil (src/sse/services/auth.js:552)
	// — and re-deriving it from the rule table would be a second copy of the
	// same decision.
	Quota bool

	// Banned reports that the provider banned the account rather than throttled
	// it: the caller parks it for BannedAccountCooldown and keeps rotating, since
	// the ban says nothing about the other accounts.
	Banned bool
	// Fatal reports a request-level rejection: the caller returns the error
	// without locking or rotating.
	Fatal bool
	// RequestRejected and RequestTooLarge carry the fatal sub-reason.
	RequestRejected bool
	RequestTooLarge bool
}

// ClassifyError classifies an upstream error by matching text and status against ErrorRules.
// Returns the cooldown duration and new backoff level.
// IsAntigravityDetailFreeRefusal identifies the exact 429 the VPS reproduces
// on long agent/tool turns while the same account/model answers 200 to a
// minimal dashboard test. Unlike a real quota response, it carries no reset,
// RetryInfo, quota bucket, model capacity detail or individual-quota wording.
// Google uses the same RESOURCE_EXHAUSTED status for this request fingerprint
// verdict, so matching the status alone or the broad `resource_exhausted` token
// parks a healthy account incorrectly.
func IsAntigravityDetailFreeRefusal(statusCode int, errorText string) bool {
	if statusCode != http.StatusTooManyRequests {
		return false
	}
	lower := strings.ToLower(errorText)
	return strings.Contains(lower, "resource has been exhausted (e.g. check quota).") &&
		!strings.Contains(lower, "resets in") &&
		!strings.Contains(lower, "quotareset") &&
		!strings.Contains(lower, "retrydelay") &&
		!strings.Contains(lower, "individual quota")
}

// Matches Next.js checkFallbackError() in open-sse/services/accountFallback.js.
func ClassifyError(statusCode int, errorText string, backoffLevel int) ErrorClassification {
	return ClassifyErrorForProvider(statusCode, errorText, backoffLevel, "")
}

// ClassifyErrorForProvider is ClassifyError with provider-scoped rules
// applied: provider is the canonical provider id the request routed to
// (aliases are resolved here, so `cbai` matches the codebuddy-intl rules).
func ClassifyErrorForProvider(statusCode int, errorText string, backoffLevel int, provider string) ErrorClassification {
	if provider != "" {
		provider = ResolveAlias(provider)
	}
	if provider == "antigravity" && IsAntigravityDetailFreeRefusal(statusCode, errorText) {
		newLevel := min(backoffLevel+1, BackoffConfig.MaxLevel)
		return ErrorClassification{
			ShouldFallback:  true,
			CooldownMs:      GetQuotaCooldown(newLevel),
			NewBackoffLevel: newLevel,
		}
	}
	lowerError := ""
	if errorText != "" {
		lowerError = strings.ToLower(errorText)
	}

	for _, rule := range ErrorRules {
		// Text-based match (substring, case-insensitive)
		if rule.Text != "" && lowerError != "" && strings.Contains(lowerError, rule.Text) {
			if rule.Provider != "" && rule.Provider != provider {
				continue
			}
			if rule.Banned {
				// The verdict carries the ban window itself, not zero: a caller
				// that only reads the cooldown must still park the account for the
				// ban rather than hand it straight back to the pool
				// (upstream errorConfig.js:53 BANNED_ACCOUNT_COOLDOWN_MS).
				return ErrorClassification{
					ShouldFallback:  true,
					CooldownMs:      int(BannedAccountCooldown / time.Millisecond),
					NewBackoffLevel: 0,
					Banned:          true,
				}
			}
			if rule.Backoff {
				newLevel := min(backoffLevel+1, BackoffConfig.MaxLevel)
				return ErrorClassification{
					ShouldFallback:  true,
					CooldownMs:      GetQuotaCooldown(newLevel),
					NewBackoffLevel: newLevel,
					Banned:          rule.Banned,
					Fatal:           rule.Fatal,
					RequestRejected: rule.RequestRejected,
					RequestTooLarge: rule.RequestTooLarge,
				}
			}
			// A verdict that is not a burst does not advance the exponential
			// ladder, and it does not keep an old level either: upstream's
			// checkFallbackError answers `newBackoffLevel: 0` for these rules
			// (open-sse/services/accountFallback.js), which is what the stored
			// row then carries. Keeping a raised level would make a spent
			// allowance look like a repeated burst on every later read.
			return ErrorClassification{
				ShouldFallback:  true,
				CooldownMs:      rule.CooldownMs,
				NewBackoffLevel: 0,
				Quota:           rule.Quota,
				Banned:          rule.Banned,
				Fatal:           rule.Fatal,
				RequestRejected: rule.RequestRejected,
				RequestTooLarge: rule.RequestTooLarge,
			}
		}

		// Status-based match. The provider scope applies here as well: a lane whose
		// status means something specific (Antigravity answers 400 for a request
		// Google rejected before looking at the account) must not teach the rule to
		// every other provider.
		if rule.Status != 0 && rule.Status == statusCode {
			if rule.Provider != "" && rule.Provider != provider {
				continue
			}
			if rule.Backoff {
				newLevel := min(backoffLevel+1, BackoffConfig.MaxLevel)
				return ErrorClassification{
					ShouldFallback:  true,
					CooldownMs:      GetQuotaCooldown(newLevel),
					NewBackoffLevel: newLevel,
					Banned:          rule.Banned,
					Fatal:           rule.Fatal,
					RequestRejected: rule.RequestRejected,
					RequestTooLarge: rule.RequestTooLarge,
				}
			}
			// Same as the text path: a non-burst verdict resets the ladder.
			return ErrorClassification{
				ShouldFallback:  true,
				CooldownMs:      rule.CooldownMs,
				NewBackoffLevel: 0,
				Quota:           rule.Quota,
				Banned:          rule.Banned,
				Fatal:           rule.Fatal,
				RequestRejected: rule.RequestRejected,
				RequestTooLarge: rule.RequestTooLarge,
			}
		}
	}
	// Upstream parity (open-sse/services/accountFallback.js checkFallbackError):
	// request-scoped 4xx that match no rule say nothing about the credential,
	// so the account must not be cooled down. Account-scoped statuses keep
	// their rules above (401/402/403/404/429 + quota/capacity text rules).
	if statusCode >= 400 && statusCode < 500 && statusCode != 401 && statusCode != 402 && statusCode != 403 && statusCode != 429 {
		return ErrorClassification{ShouldFallback: false}
	}

	// Default: transient cooldown for any unmatched error
	return ErrorClassification{
		ShouldFallback:  true,
		CooldownMs:      TransientCooldownMs,
		NewBackoffLevel: backoffLevel,
	}
}
