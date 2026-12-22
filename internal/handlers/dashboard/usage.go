package dashboard

import (
	"context"
	json "encoding/json/v2"
	"net/http"
	"time"

	"panrouter/proxy/internal/db"
	"panrouter/proxy/internal/fetchgate"
	"panrouter/proxy/internal/handlers/chat"
	"panrouter/proxy/internal/handlerutil"
	"panrouter/proxy/internal/log"
	"panrouter/proxy/internal/models"
	"panrouter/proxy/internal/providers"
)

// quotaFetchGate paces every live quota read this handler makes (issue #30).
//
// The quota tracker refreshes every visible connection in one tick, so a user
// with ten accounts behind one office IP fired ten quota reads within a few
// milliseconds. Google answered 429, and the chat path reads a 429 as real
// quota exhaustion — locking accounts whose tokens were still live, and taking
// the paid combos down with them. Upstream decolua/panrouter has no throttle here
// either, so this is a deliberate gap and not a parity regression.
//
// The floor is 250ms with up to 120ms of jitter on top: enough that a burst
// stops looking like a fleet sharing one egress IP, cheap enough that ten
// accounts still refresh inside a couple of seconds. Only the start of a
// request is paced, so a single account's manual refresh is never delayed.
var quotaFetchGate = fetchgate.New(250*time.Millisecond, 120*time.Millisecond)

// acquireQuotaSlot blocks until this request may talk to the provider. It
// returns false when the client gave up while queued — usually a dashboard
// that navigated away mid-refresh — in which case the caller abandons the
// fetch instead of spending an upstream request on a response nobody reads.
func acquireQuotaSlot(w http.ResponseWriter, r *http.Request) bool {
	if err := quotaFetchGate.Acquire(r.Context()); err != nil {
		if r.Context().Err() == nil {
			handlerutil.WriteJSONError(w, http.StatusInternalServerError, err.Error())
		}
		return false
	}
	return true
}

// HandleGetConnectionUsage handles GET /api/usage/{connectionId}
//
// Upstream parity (src/app/api/usage/[connectionId]/route.js): an OAuth
// connection inside its expiry window is refreshed before the read, and a
// provider that reports an auth failure as a message rather than a status is
// force-refreshed and read once more. Both halves are what keep a stale token
// from surfacing as "quota API rejected the current token. Chat may still
// work." while chat traffic — refreshing on its own path — keeps working
// (#78 item 4).
func (h *DashboardHandler) HandleGetConnectionUsage(w http.ResponseWriter, r *http.Request) {
	connID := getURLParam(r, "connectionId")
	if connID == "" {
		connID = getURLParam(r, "id")
	}
	if connID == "" {
		handlerutil.WriteJSONError(w, http.StatusBadRequest, "missing connectionId")
		return
	}

	conn, err := h.Repo.GetProviderConnectionByID(connID)
	if err != nil {
		handlerutil.WriteJSONError(w, http.StatusInternalServerError, err.Error())
		return
	}
	if conn == nil {
		handlerutil.WriteJSONError(w, http.StatusNotFound, "connection not found")
		return
	}

	var data map[string]any
	if conn.Data != "" {
		_ = json.Unmarshal([]byte(conn.Data), &data)
	}

	// Live provider quota fetchers (ports of open-sse/services/usage/*.js).
	// Antigravity keeps its existing dedicated path below.
	if !acquireQuotaSlot(w, r) {
		return
	}

	connClient, proxyErr := h.usageHTTPClientForConnection(conn)
	if proxyErr != nil {
		handlerutil.WriteJSON(w, http.StatusOK, usageResult{
			plan:       conn.Provider,
			message:    "Proxy unavailable: " + proxyErr.Error(),
			ineligible: antigravityCachedVerdict(conn),
		}.toResponse())
		return
	}
	ctx := withUsageHTTPClient(r.Context(), connClient)

	creds := usageCredentials{raw: data, provider: conn.Provider}
	// A pre-read refresh only makes sense when the token is inside its expiry
	// window. When it is not, the single retry below is the one attempt: a
	// second call would repeat a request whose outcome is already known.
	preRead := usageRefreshOutcome{}
	if creds.needsRefresh() {
		preRead = h.runUsageRefresh(ctx, conn, creds)
		if preRead.err != nil {
			log.Warn("usage", "credential refresh failed", "provider", conn.Provider, "conn", connID, "error", preRead.err)
		}
	}

	res, ok := fetchProviderUsage(ctx, conn.Provider, data)
	// Upstream force-refreshes and retries exactly once here
	// (src/app/api/usage/[connectionId]/route.js): a stored access token can age
	// out while the refresh token is still good. That retry is only worth a call
	// when this request has not already had one and it failed — repeating a
	// rejected exchange just spent the call twice and logged the same failure
	// twice, which is what the double warning per account came from.
	if ok && !preRead.attempted && isAuthExpiredUsageMessage(res) {
		retry := h.runUsageRefresh(ctx, conn, creds)
		if retry.err != nil {
			log.Warn("usage", "forced credential refresh failed", "provider", conn.Provider, "conn", connID, "error", retry.err)
		} else if retry.refreshed {
			if retried, retryOK := fetchProviderUsage(ctx, conn.Provider, data); retryOK {
				recordProviderUsageReading(conn, retried)
				handlerutil.WriteJSON(w, http.StatusOK, retried.toResponse())
				return
			}
		}
	}
	if ok {
		recordProviderUsageReading(conn, res)
		handlerutil.WriteJSON(w, http.StatusOK, res.toResponse())
		return
	}

	// Antigravity quota resolution (dashboard presentation with tier check +
	// weekly overlay — parity with open-sse/services/usage/google.js).
	if conn.Provider == "antigravity" && data != nil {
		accessToken, _ := data["accessToken"].(string)
		projectID, _ := data["projectId"].(string)
		if accessToken != "" {
			// The slot above is already held; taking a second one made every
			// Antigravity account queue for two consecutive 250ms gaps even
			// though it issues one burst of upstream reads.

			// The gate is paced on the request context, not this deadline, so a
			// long queue cannot expire a fetch that has not started yet; the
			// 30s budget covers the upstream call itself.
			agCtx, cancel := context.WithTimeout(ctx, 30*time.Second)
			defer cancel()

			res := fetchAntigravityDashboardUsage(agCtx, accessToken, projectID)
			// Feed the pre-filter from the same reading the dashboard shows: a
			// flagged account is skipped before the next request goes out, and a
			// healthy or no-opinion reading releases a stale flag. Upstream
			// records the verdict at exactly this point (usage.js).
			chat.RecordAntigravityEligibility(conn.ID, res.ineligible)
			healthyEligibility := res.ineligible != nil && res.ineligible.Eligible
			if healthyEligibility || (res.ineligible == nil && res.message == "") {
				if clearErr := h.Repo.ClearConnectionVerificationPark(conn.ID); clearErr != nil {
					log.Warn("dashboard", "clear verification park failed", "connection", conn.ID, "error", clearErr)
				}
			}
			if res.ineligible != nil && !res.ineligible.Eligible {
				reason := res.ineligible.ReasonCode
				if reason == "" {
					reason = "VALIDATION_REQUIRED"
				}
				if markErr := h.Repo.MarkConnectionVerificationRequired(conn.ID, reason, "Verification required ("+reason+")", res.ineligible.ValidationURL, time.Now().UTC().Add(24*time.Hour)); markErr != nil {
					log.Warn("dashboard", "mark verification required failed", "connection", conn.ID, "error", markErr)
				}
			}
			handlerutil.WriteJSON(w, http.StatusOK, res.toResponse())
			return
		}
	}

	// Fallback for connections with rate limit or locks in data
	respQuotas := make(map[string]any)
	if data != nil {
		// The account's own park, read through the same predicate routing uses so
		// the panel and the selector cannot disagree about when the account is
		// usable again. That reader answers with the whole-account quota park the
		// chat path recorded when the provider said the budget was spent
		// (quotaExhaustedUntil), falling back to the generic cooldown, and it
		// reports nothing for a date that has already lapsed — upstream's
		// cooldown readout reads the same field first and ignores an expired one
		// (src/shared/utils/cooldown.js:42, open-sse/services/routerQuotaState.js:56).
		if until, ok := db.ConnectionCooldownUntil(conn.Data); ok {
			respQuotas["default"] = map[string]any{
				"remainingPercentage": 0,
				"resetAt":             until.UTC().Format(time.RFC3339),
				"displayName":         conn.Provider,
			}
		}
		for k, v := range data {
			if len(k) > 10 && k[:10] == "modelLock_" {
				model := k[10:]
				if lockStr, ok := v.(string); ok && lockStr != "" {
					respQuotas[model] = map[string]any{
						"remainingPercentage": 0,
						"resetAt":             lockStr,
						"displayName":         model,
					}
				}
			}
		}
	}

	handlerutil.WriteJSON(w, http.StatusOK, usageResult{
		plan:       conn.Provider,
		quotas:     respQuotas,
		ineligible: antigravityCachedVerdict(conn),
	}.toResponse())
}

// recordProviderUsageReading feeds the per-provider pre-filters from the reading
// the dashboard is about to show, so routing and the panel never disagree about
// whether an account still has quota. Upstream records at exactly this point
// (open-sse/services/usage.js: `if (provider === "kiro") recordKiroUsage(...)`).
//
// Kiro only: its monthly cap refuses every model on the account, and the 402 that
// says so arrives after a request has already been spent. Remembering the
// reading lets the next request skip the account before it goes upstream.
func recordProviderUsageReading(conn *models.ProviderConnection, res usageResult) {
	if conn == nil {
		return
	}
	if providers.ResolveAlias(conn.Provider) == "kiro" {
		chat.RecordKiroUsage(conn.ID, res.quotas)
	}
	// MiniMax Code: the M Plan window or the credit balance running out parks the
	// account for the rest of the working day, and the reading is what releases it
	// when the plan refills (open-sse/services/usage.js: recordMiniMaxUsage).
	if providers.IsMinimaxCodeLane(conn.Provider) {
		chat.RecordMiniMaxUsage(conn.ID, res.quotas)
	}
}

// antigravityCachedVerdict returns the eligibility flag this deployment already
// recorded for an Antigravity connection, or nil. The quota API is not asked
// about eligibility on every dashboard poll — a token-less or locked connection
// never reaches it — so a response with no reading of its own still surfaces the
// flag (upstream src/app/api/usage/[connectionId]/route.js:216-222).
//
// The cached entry carries no verification link: the persisted row deliberately
// holds no URL (see internal/providers/antigravity_ban.go, which treats the link
// as a credential), so the badge shows the reason without one.
func antigravityCachedVerdict(conn *models.ProviderConnection) *chat.AntigravityEligibility {
	if conn == nil || conn.Provider != "antigravity" {
		return nil
	}
	cached := chat.GetAntigravityIneligibility(conn.ID)
	if cached == nil {
		return nil
	}
	return &chat.AntigravityEligibility{ReasonCode: cached.ReasonCode, ValidationURL: cached.ValidationURL}
}

// HandleGetUsageProviders handles GET /api/usage/providers
func (h *DashboardHandler) HandleGetUsageProviders(w http.ResponseWriter, r *http.Request) {
	conns, err := h.Repo.GetProviderConnections("", false)
	if err != nil {
		handlerutil.WriteJSONError(w, http.StatusInternalServerError, err.Error())
		return
	}

	seen := make(map[string]bool)
	type ProviderItem struct {
		ID   string `json:"id"`
		Name string `json:"name"`
	}
	var list []ProviderItem
	for _, c := range conns {
		if c.Provider != "" && !seen[c.Provider] {
			canonical := providers.ResolveAlias(c.Provider)
			if cfg, ok := providers.KnownProviders[canonical]; ok && cfg.Hidden {
				continue
			}
			seen[c.Provider] = true
			list = append(list, ProviderItem{
				ID:   c.Provider,
				Name: c.Provider,
			})
		}
	}
	handlerutil.WriteJSON(w, http.StatusOK, map[string]any{
		"providers": list,
	})
}

// usageHTTPClientForConnection resolves the connection's proxy/relay client so
// usage reads, check-release, and credential refreshes leave over the same
// egress as chat rather than leaking the host's direct IP.
func (h *DashboardHandler) usageHTTPClientForConnection(conn *models.ProviderConnection) (*http.Client, error) {
	if h == nil || h.Repo == nil || conn == nil {
		return usageHTTPClient, nil
	}
	ch := &chat.ChatHandler{Repo: h.Repo, Client: usageHTTPClient}
	client, err := ch.ResolveClientForStoredConnection(conn)
	if err != nil {
		return nil, err
	}
	if client == nil {
		return usageHTTPClient, nil
	}
	return client, nil
}
