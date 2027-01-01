package providers

import (
	"net/http"
	"testing"
	"time"
)

func TestClassifyError_CapacityExhausted(t *testing.T) {
	// Status 503 with MODEL_CAPACITY_EXHAUSTED
	cls := ClassifyError(http.StatusServiceUnavailable, "No capacity available for model gemini-3.8-flash-tiered on the server MODEL_CAPACITY_EXHAUSTED", 0)
	if !cls.ShouldFallback {
		t.Error("expected fallback for capacity exhausted error")
	}
	if cls.NewBackoffLevel != 1 {
		t.Errorf("expected backoff level 1, got %d", cls.NewBackoffLevel)
	}
	if cls.CooldownMs != 2000 {
		t.Errorf("expected 2000ms cooldown, got %d", cls.CooldownMs)
	}
}

// TestClassifyError_ResourceExhausted429 pins the verdict Google answers a
// spent Antigravity/Cloud Code quota with:
//
//	429 {"error":{"code":429,"message":"Resource has been exhausted (e.g. check
//	     quota).","status":"RESOURCE_EXHAUSTED"}}
//
// Upstream lists `resource_exhausted` in QUOTA_EXHAUSTED_SIGNALS
// (open-sse/config/quotaWindows.js:196), and every signal in that list is a
// daily-quota rule: `shouldFallback: true`, `newBackoffLevel: 0` and a
// cooldown the provider's window decides. The exponential ladder must NOT
// advance here — the account is empty, not chatty, and a growing backoff on it
// is what re-dials a guaranteed-failed call every few seconds for the rest of
// the window.
func TestClassifyError_ResourceExhausted429(t *testing.T) {
	cls := ClassifyError(http.StatusTooManyRequests, "Resource has been exhausted (e.g. check quota). RESOURCE_EXHAUSTED", 0)
	if !cls.ShouldFallback {
		t.Error("expected fallback for 429 resource exhausted")
	}
	if !cls.Quota {
		t.Errorf("a spent quota must be a quota verdict, not a burst: %+v", cls)
	}
	if cls.NewBackoffLevel != 0 {
		t.Errorf("expected backoff level 0, got %d", cls.NewBackoffLevel)
	}
}

// TestClassifyErrorForProvider_AntigravityDetailFree429IsNotQuota pins the
// fingerprint refusal the VPS reproduces: a minimal dashboard test for the same
// account/model answers 200, while a long agent/tool turn gets exactly this
// body. It names no reset, quota row, RetryInfo, model capacity or error detail,
// so treating it as spent weekly quota parks a healthy account for an hour.
func TestClassifyErrorForProvider_AntigravityDetailFree429IsNotQuota(t *testing.T) {
	cls := ClassifyErrorForProvider(http.StatusTooManyRequests,
		"Resource has been exhausted (e.g. check quota). RESOURCE_EXHAUSTED", 0, "antigravity")
	if !cls.ShouldFallback {
		t.Fatal("expected a retryable model refusal")
	}
	if cls.Quota {
		t.Fatalf("detail-free Antigravity 429 must not be classified as spent quota: %+v", cls)
	}
	if cls.NewBackoffLevel != 1 || cls.CooldownMs != 2000 {
		t.Errorf("classification = %+v, want first transient backoff (level 1, 2000ms)", cls)
	}
}

func TestClassifyError_CreditExhaustionParksForAnHour(t *testing.T) {
	// A spent budget is not a rate limit: the exponential ladder must not
	// advance, and the account must be parked for the long quota cooldown
	// instead of the 2-second backoff floor. Retrying a zero balance every
	// two seconds burns a guaranteed-failed upstream call and makes the
	// dashboard show a false recovery.
	for _, text := range []string{
		"Insufficient credits to complete this request",
		"Your credit balance is too low to access the API",
	} {
		cls := ClassifyError(http.StatusBadRequest, text, 0)
		if !cls.ShouldFallback {
			t.Errorf("expected fallback for %q, got %+v", text, cls)
		}
		if cls.NewBackoffLevel != 0 {
			t.Errorf("expected backoff level unchanged for %q, got %d", text, cls.NewBackoffLevel)
		}
		if cls.CooldownMs != QuotaExhaustedCooldownMs {
			t.Errorf("expected %dms cooldown for %q, got %d", QuotaExhaustedCooldownMs, text, cls.CooldownMs)
		}
	}
	// A 400 that carries no account fault still says nothing about the credential.
	cls := ClassifyError(http.StatusBadRequest, "invalid request body", 0)
	if cls.ShouldFallback {
		t.Errorf("expected no fallback for a plain 400, got %+v", cls)
	}
}

func TestClassifyError_Status503Fallback(t *testing.T) {
	// Plain 503 without specific matching text should trigger backoff via status rule
	cls := ClassifyError(http.StatusServiceUnavailable, "", 0)
	if !cls.ShouldFallback {
		t.Error("expected fallback for 503")
	}
	if cls.NewBackoffLevel != 1 {
		t.Errorf("expected backoff level 1 for 503, got %d", cls.NewBackoffLevel)
	}
}

func TestClassifyError_RequestScoped4xxNoFallback(t *testing.T) {
	// Upstream parity (checkFallbackError): request-scoped 4xx must not lock the account.
	for _, status := range []int{http.StatusBadRequest, http.StatusMethodNotAllowed, http.StatusConflict, http.StatusUnprocessableEntity} {
		cls := ClassifyError(status, "bad request body", 0)
		if cls.ShouldFallback {
			t.Errorf("expected no fallback for %d, got %+v", status, cls)
		}
	}
	// Account-scoped statuses keep fallback.
	for _, status := range []int{http.StatusUnauthorized, http.StatusPaymentRequired, http.StatusForbidden, http.StatusTooManyRequests} {
		cls := ClassifyError(status, "", 0)
		if !cls.ShouldFallback {
			t.Errorf("expected fallback for %d, got %+v", status, cls)
		}
	}
	// 404 keeps its rule (upstream NON_RETRIABLE + status rule).
	cls := ClassifyError(http.StatusNotFound, "", 0)
	if !cls.ShouldFallback {
		t.Errorf("expected fallback for 404, got %+v", cls)
	}
}

func TestClassifyDeepSeekWebAccountRefusals(t *testing.T) {
	// A ban names the account, so it parks it far longer than the generic
	// 2-minute 403 rule would.
	ban := ClassifyErrorForProvider(http.StatusForbidden, "deepseek-web: the upstream refused this account: user is banned", 0, "deepseek-web")
	if !ban.ShouldFallback {
		t.Error("a banned account must fall back")
	}
	if ban.CooldownMs != cooldownBannedAccount {
		t.Errorf("ban cooldown = %dms, want %dms", ban.CooldownMs, cooldownBannedAccount)
	}
	// An address refusal is a different verdict: the account is fine, the
	// egress is not, so the pause is short.
	address := ClassifyErrorForProvider(http.StatusForbidden, "deepseek-web: the upstream refused this address: ip access restricted", 0, "deepseek-web")
	if !address.ShouldFallback {
		t.Error("an address refusal must fall back")
	}
	if address.CooldownMs != cooldownAddressRefused {
		t.Errorf("address cooldown = %dms, want %dms", address.CooldownMs, cooldownAddressRefused)
	}
	// The rules are scoped to deepseek-web: another provider's 403 keeps the
	// generic 2-minute rule.
	other := ClassifyErrorForProvider(http.StatusForbidden, "the upstream refused this account", 0, "gemini")
	if other.CooldownMs != cooldownLong {
		t.Errorf("other provider 403 cooldown = %dms, want %dms", other.CooldownMs, cooldownLong)
	}
}

func TestClassifyError_ImproperlyFormedRequestNoPark(t *testing.T) {
	// "improperly formed request" is a caller payload error, not an account
	// outage: it must not park a healthy account behind cooldownLong. With the
	// rule removed, a 400 that matches no rule falls through to no-fallback.
	cls := ClassifyError(http.StatusBadRequest, "improperly formed request", 0)
	if cls.ShouldFallback {
		t.Errorf("expected no fallback for improperly formed request, got %+v", cls)
	}
	if cls.CooldownMs != 0 {
		t.Errorf("expected zero cooldown for improperly formed request, got %d", cls.CooldownMs)
	}
}

func TestClassifyError_AntigravityTOSBan(t *testing.T) {
	wantBanMs := int(BannedAccountCooldown / time.Millisecond)
	ban := ClassifyErrorForProvider(http.StatusForbidden, "This service has been disabled in this account for violation of Terms of Service.", 0, "antigravity")
	if !ban.ShouldFallback || !ban.Banned {
		t.Errorf("expected ShouldFallback=true and Banned=true for Antigravity ToS ban, got %+v", ban)
	}
	if ban.CooldownMs != wantBanMs {
		t.Errorf("ban cooldown = %dms, want %dms", ban.CooldownMs, wantBanMs)
	}
	for _, provider := range []string{"antigravity", "gemini", "gemini-cli"} {
		for _, text := range []string{
			"Your account has been suspended",
			"Account suspended by Google",
			"account has been disabled",
			"account has been deactivated",
		} {
			cls := ClassifyErrorForProvider(http.StatusForbidden, text, 0, provider)
			if !cls.Banned || cls.CooldownMs != wantBanMs {
				t.Errorf("%s %q = %+v, want Banned=true CooldownMs=%d", provider, text, cls, wantBanMs)
			}
		}
	}
	// Bare tos_violation is not scoped to cloudcode-pa, so it does not earn
	// the 24h ban cooldown; it falls through to the generic 403 rule.
	bare := ClassifyErrorForProvider(http.StatusForbidden, "tos_violation", 0, "antigravity")
	if bare.CooldownMs == cooldownBannedAccount {
		t.Errorf("bare tos_violation cooldown = %dms, want %dms (generic 403)", bare.CooldownMs, cooldownLong)
	}
	// Other providers keep the generic 2-minute 403 rule.
	other := ClassifyErrorForProvider(http.StatusForbidden, "tos_violation", 0, "gemini")
	if other.CooldownMs != cooldownLong {
		t.Errorf("other provider 403 cooldown = %dms, want %dms", other.CooldownMs, cooldownLong)
	}

	if !LooksLikePermanentFailure("this service has been disabled in this account") {
		t.Error("expected ban message to classify as permanent failure")
	}
	if !LooksLikePermanentFailure("tos_violation") {
		t.Error("expected tos_violation to classify as permanent failure")
	}
	if LooksLikePermanentFailure("rate limit") {
		t.Error("expected throttle to not classify as permanent failure")
	}
}

func TestClassifyError_AntigravityVerificationParks24h(t *testing.T) {
	cases := []struct {
		name     string
		provider string
		body     string
		wantMs   int
	}{
		{
			name:     "validation required on antigravity",
			provider: "antigravity",
			body:     `{"error":{"code":403,"message":"Verify your account to continue.","status":"PERMISSION_DENIED","details":[{"reason":"VALIDATION_REQUIRED"}]}}`,
			wantMs:   cooldownBannedAccount,
		},
		{
			name:     "verify wording via ag alias",
			provider: "ag",
			body:     "Verify your account to continue.",
			wantMs:   cooldownBannedAccount,
		},
		{
			name:     "restricted age on antigravity",
			provider: "antigravity",
			body:     `{"reasonCode":"RESTRICTED_AGE"}`,
			wantMs:   cooldownBannedAccount,
		},
		{
			name:     "other providers keep generic 2m 403 cooldown",
			provider: "gemini",
			body:     "Verify your account to continue. VALIDATION_REQUIRED",
			wantMs:   cooldownLong,
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			cls := ClassifyErrorForProvider(http.StatusForbidden, tc.body, 0, tc.provider)
			if !cls.ShouldFallback {
				t.Fatalf("ShouldFallback = false, want true")
			}
			if cls.Banned {
				t.Fatalf("Banned = true, want false (24h park, not permanent ban)")
			}
			if cls.CooldownMs != tc.wantMs {
				t.Errorf("CooldownMs = %d, want %d", cls.CooldownMs, tc.wantMs)
			}
		})
	}
}

func TestIsAgnesFreeUserRateLimit(t *testing.T) {
	tests := []struct {
		name     string
		provider string
		status   int
		text     string
		body     string
		want     bool
	}{
		{
			name:     "exact agnes free-user rate limit 429",
			provider: "agnes",
			status:   http.StatusTooManyRequests,
			text:     "You have reached the rate limit for free users. Please try again later.",
			want:     true,
		},
		{
			name:     "agnes-ai alias free_user_rate_limit token",
			provider: "agnes-ai",
			status:   http.StatusTooManyRequests,
			body:     `{"error":{"code":"free_user_rate_limit","message":"rate limit for free users"}}`,
			want:     true,
		},
		{
			name:     "rejects generic 429 burst",
			provider: "agnes",
			status:   http.StatusTooManyRequests,
			text:     "Rate limit exceeded. Too many requests.",
			want:     false,
		},
		{
			name:     "rejects daily text quota exhaustion",
			provider: "agnes",
			status:   http.StatusTooManyRequests,
			text:     "You have used up today's text quota and are now limited to 1 request every 3 minutes.",
			want:     false,
		},
		{
			name:     "rejects quota exhaustion even if body mentions free users",
			provider: "agnes",
			status:   http.StatusTooManyRequests,
			text:     "Quota exceeded for free users: insufficient_quota",
			want:     false,
		},
		{
			name:     "rejects non-agnes providers",
			provider: "openai",
			status:   http.StatusTooManyRequests,
			text:     "You have reached the rate limit for free users.",
			want:     false,
		},
		{
			name:     "rejects 500 error",
			provider: "agnes",
			status:   http.StatusInternalServerError,
			text:     "rate limit for free users",
			want:     false,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got := IsAgnesFreeUserRateLimit(tt.provider, tt.status, tt.text, []byte(tt.body))
			if got != tt.want {
				t.Errorf("IsAgnesFreeUserRateLimit(%q, %d) = %v, want %v", tt.provider, tt.status, got, tt.want)
			}
		})
	}
}
