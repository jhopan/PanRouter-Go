package chat

import (
	"net/http"
	"sync"
	"time"

	"panrouter/proxy/internal/db"
	"panrouter/proxy/internal/handlers/shared"
	"panrouter/proxy/internal/middleware"
	"panrouter/proxy/internal/models"
	"panrouter/proxy/internal/promptcache"
	"panrouter/proxy/internal/proxy"
	"panrouter/proxy/internal/resilience"
	"panrouter/proxy/internal/semanticcache"
)

type comboStickyState struct {
	Index               int
	ConsecutiveUseCount int
	// ServingIndex is the model index currently owning the turn. Mid-turn
	// requests reuse it so a tool-use sequence stays on the same provider,
	// even after Index has advanced for the next turn.
	ServingIndex int

	// Weighted round-robin state
	Sig            string
	CurrentWeights map[string]int
	LastSeat       string
	ServingRotated []string
}

// smartStickyEntry is one session's pinned model in the smart strategy.
type smartStickyEntry struct {
	Model    string
	LastUsed time.Time
}

// ChatHandler handles /v1/chat/completions (OpenAI) and /v1/messages (Claude) endpoints.
type ChatHandler struct {
	Repo       *db.Repo
	Client     *http.Client
	TokenSaver *shared.TokenSaverConfig
	// RateLimiter is the process-wide limiter the request path charges against.
	// The handler holds it so the metering path can reconcile a TPM
	// reservation once the real usage is known: the estimate is taken
	// pre-dispatch, but only the response knows what the turn actually cost.
	RateLimiter   *middleware.RateLimiter
	SemanticCache *semanticcache.Cache
	// PromptCache is the byte-bounded exact-prompt cache. Distinct from
	// SemanticCache: this one keys on an identical request body and stores the
	// response verbatim, which is what makes its footprint predictable enough
	// to bound in bytes.
	PromptCache *promptcache.Cache
	// Resilience is the provider-level admission control: one breaker per
	// provider plus one semaphore per provider:account:proxy. In-memory and
	// process-local — the persisted per-connection model locks stay the
	// per-account layer, this one is per-provider and fast.
	Resilience  *resilience.Controller
	stickyMu    sync.Mutex
	stickyState map[string]*comboStickyState

	// deprecationCache throttles kv writes when a provider retires a model:
	// every request at a dead combo entry arrives as a fresh 410, and each
	// one would otherwise upsert the same row.
	deprecationMu    sync.Mutex
	deprecationCache map[string]time.Time
	// cooldownCache throttles kv writes when a model is cooled down after a
	// live failure, so repeated failures within a single request window do not
	// hammer the kv table with identical cooldown upserts.
	cooldownCache map[string]time.Time
	// smartSticky pins the model a session's smart-routed combo settles on,
	// so later turns reuse the provider holding the warm prompt cache.
	smartStickyMu sync.Mutex
	smartSticky   map[string]smartStickyEntry
	// timeoutBench holds, per combo member, when its response-timeout grace
	// period ends. See benchTimedOutModel.
	timeoutBenchMu sync.Mutex
	timeoutBench   map[string]time.Time
	// comboBudgetMu guards comboBudget, the per-combo call counter behind the
	// BudgetCalls admission gate. See comboBudgetExhausted.
	comboBudgetMu sync.Mutex
	comboBudget   map[string]*comboBudgetCounter
	// SessionAffinity pins client sessions to upstream connection accounts.
	sessionAffinityMu sync.Mutex
	SessionAffinity   *SessionAffinityStore
	// agnesCooldown tracks 15m per-relay cooldowns reported to the private
	// Agnes WARP relay endpoint (/v1/agnes/cooldown).
	agnesCooldownMu sync.Mutex
	agnesCooldown   *agnesCooldownStore
}

// Type aliases for shared types
type ModelInfo = shared.ModelInfo

// ProviderConnection is the stored connection row.
type ProviderConnection = models.ProviderConnection
type ConnectionData = shared.ConnectionData
type UsageLogInfo = shared.UsageLogInfo
type streamMetrics = shared.StreamMetrics
type upstreamError = proxy.UpstreamError
