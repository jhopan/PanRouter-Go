package dashboard

import (
	"context"
	json "encoding/json/v2"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strings"
	"time"

	"panrouter/proxy/internal/db"
	"panrouter/proxy/internal/handlerutil"
	"panrouter/proxy/internal/providers"
)

// countProxyPoolBindings counts, per pool, what still points at it. A pool is
// in use by a connection that pins it, by a provider strategy that pins it, or
// by any provider rotating across the active pools — the last case covers every
// pool rotation would pick, so none of them can be deleted underneath it.
func (h *DashboardHandler) countProxyPoolBindings() map[string]int {
	boundCounts := make(map[string]int)
	conns, _ := h.Repo.GetProviderConnections("", false)
	for _, c := range conns {
		if c == nil {
			continue
		}
		var dataMap map[string]any
		if c.Data != "" {
			_ = json.Unmarshal([]byte(c.Data), &dataMap)
		}
		poolID := handlerutil.GetString(dataMap, "proxyPoolId")
		if poolID == "" {
			if psd, ok := dataMap["providerSpecificData"].(map[string]any); ok {
				poolID = handlerutil.GetString(psd, "proxyPoolId")
			}
		}
		if poolID != "" {
			boundCounts[poolID]++
		}
	}
	if h.Repo == nil {
		return boundCounts
	}
	settings, err := h.Repo.GetSettings()
	if err != nil || settings == nil {
		return boundCounts
	}
	var rotatingProviders []string
	for provider, strat := range settings.ProviderStrategies {
		// Same gate the chat path applies: only a NoAuth provider's
		// `rotateStrategy` means pool rotation, so counting rotation usage for
		// a keyed provider would refuse deletion of pools nobody rotates over.
		if db.IsProxyPoolRotation(strat.ProxyRotateStrategy) && providers.IsNoAuthProvider(provider) {
			rotatingProviders = append(rotatingProviders, provider)
		}
		if strat.ProxyPoolID != "" && strat.ProxyPoolID != "__none__" {
			boundCounts[strat.ProxyPoolID]++
		}
	}
	for _, provider := range rotatingProviders {
		// Rotation draws from active pools visible to this provider, so pools
		// scoped exclusively to another provider (e.g. agnes) are not marked
		// bound by unrelated NoAuth rotation.
		for _, id := range h.Repo.ActivePoolIDsForProvider(provider) {
			if boundCounts[id] == 0 {
				boundCounts[id] = 1
			}
		}
	}
	return boundCounts
}

// autoProxyPool is the block-assigned WARP relay shown on an Agnes account row
// that has no explicit proxyPoolId pin.
type autoProxyPool struct {
	ID   string
	Name string
}

// agnesAutoProxyPools returns the computed relay for every active, unpinned
// Agnes connection. The chat path applies the same db.AgnesBlockPoolMap, so the
// badge on the row names the relay that account actually egresses through.
func (h *DashboardHandler) agnesAutoProxyPools() map[string]autoProxyPool {
	if h.Repo == nil {
		return nil
	}
	scoped := h.Repo.ActiveScopedPoolIDs("agnes")
	if len(scoped) == 0 {
		return nil
	}
	conns, err := h.Repo.GetProviderConnections("agnes", true)
	if err != nil || len(conns) == 0 {
		return nil
	}
	blocks := db.AgnesBlockPoolMap(scoped, conns, time.Now())
	if len(blocks) == 0 {
		return nil
	}
	names := make(map[string]string, len(scoped))
	for _, id := range scoped {
		if pool, pErr := h.Repo.GetProxyPool(id); pErr == nil && pool != nil {
			names[id] = pool.Name
		}
	}
	out := make(map[string]autoProxyPool, len(blocks))
	for connID, poolID := range blocks {
		name := names[poolID]
		if name == "" {
			name = poolID
		}
		out[connID] = autoProxyPool{ID: poolID, Name: name}
	}
	return out
}

// isPoolRotationStrategy mirrors the accepted pool-rotation values in the chat
// package. Kept as a literal list rather than shared so the dashboard does not
// import the handler it serves.
func isPoolRotationStrategy(s string) bool {
	switch strings.ToLower(strings.TrimSpace(s)) {
	case "round-robin", "roundrobin", "random":
		return true
	}
	return false
}

// HandleGetProxyPools handles GET /api/proxy-pools.
func (h *DashboardHandler) HandleGetProxyPools(w http.ResponseWriter, r *http.Request) {
	includeUsage := r.URL.Query().Get("includeUsage") == "true"
	providerFilter := strings.TrimSpace(r.URL.Query().Get("provider"))
	pools, err := h.Repo.ListProxyPools()
	if err != nil {
		handlerutil.WriteJSONError(w, http.StatusInternalServerError, err.Error())
		return
	}
	if providerFilter != "" {
		filtered := make([]map[string]any, 0, len(pools))
		for _, p := range pools {
			scope, _ := p["providerScope"].(string)
			if db.PoolVisibleForProvider(scope, providerFilter) {
				filtered = append(filtered, p)
			}
		}
		pools = filtered
	}

	if includeUsage {
		boundCounts := h.countProxyPoolBindings()

		for _, p := range pools {
			if id, ok := p["id"].(string); ok {
				p["boundConnectionCount"] = boundCounts[id]
			}
		}
	}

	handlerutil.WriteJSON(w, http.StatusOK, map[string]any{
		"proxyPools": pools,
	})
}

// HandleCreateProxyPool handles POST /api/proxy-pools.
func (h *DashboardHandler) HandleCreateProxyPool(w http.ResponseWriter, r *http.Request) {
	body, err := io.ReadAll(r.Body)
	if err != nil {
		handlerutil.WriteJSONError(w, http.StatusBadRequest, "failed to read body")
		return
	}
	defer r.Body.Close()

	var req struct {
		Name          string   `json:"name"`
		ProxyURL      string   `json:"proxyUrl"`
		URLs          []string `json:"urls"`
		Type          string   `json:"type"`
		NoProxy       string   `json:"noProxy"`
		StrictProxy   bool     `json:"strictProxy"`
		IsActive      bool     `json:"isActive"`
		RelayToken    string   `json:"relayToken"`
		ProviderScope string   `json:"providerScope"`
		Priority      int      `json:"priority"`
	}
	if err := json.Unmarshal(body, &req); err != nil {
		handlerutil.WriteJSONError(w, http.StatusBadRequest, "invalid JSON")
		return
	}

	if req.Name == "" {
		req.Name = "Proxy Pool"
	}
	// An API caller may send a urls array (the shared dashboard's multi-URL
	// shape) instead of a single proxyUrl. Dropping it created a pool with no
	// URL, which rotation then refused to select and the dashboard showed as
	// dead. Keep every URL and seed proxyUrl from the first one.
	urls := make([]string, 0, len(req.URLs))
	for _, u := range req.URLs {
		if trimmed := strings.TrimSpace(u); trimmed != "" {
			urls = append(urls, trimmed)
		}
	}
	if strings.TrimSpace(req.ProxyURL) == "" && len(urls) > 0 {
		req.ProxyURL = urls[0]
	}
	if req.Type == "" {
		if strings.HasPrefix(req.ProxyURL, "socks") {
			req.Type = "socks5"
		} else {
			req.Type = "http"
		}
	}

	poolData := db.ProxyPoolData{
		Name:          req.Name,
		ProxyURL:      req.ProxyURL,
		URLs:          urls,
		NoProxy:       req.NoProxy,
		Type:          req.Type,
		StrictProxy:   req.StrictProxy,
		Priority:      req.Priority,
		ProviderScope: db.NormalizePoolProviderScope(req.ProviderScope),
		RelayToken:    req.RelayToken,
	}

	created, err := h.Repo.InsertProxyPool(poolData)
	if err != nil {
		handlerutil.WriteJSONError(w, http.StatusInternalServerError, err.Error())
		return
	}

	handlerutil.WriteJSON(w, http.StatusOK, created)
}

// HandleUpdateProxyPool handles PUT /api/proxy-pools/{id}.
func (h *DashboardHandler) HandleUpdateProxyPool(w http.ResponseWriter, r *http.Request) {
	id := getURLParam(r, "id")
	if id == "" {
		handlerutil.WriteJSONError(w, http.StatusBadRequest, "missing proxy pool id")
		return
	}

	body, err := io.ReadAll(r.Body)
	if err != nil {
		handlerutil.WriteJSONError(w, http.StatusBadRequest, "failed to read body")
		return
	}
	defer r.Body.Close()

	var updates map[string]any
	if err := json.Unmarshal(body, &updates); err != nil {
		handlerutil.WriteJSONError(w, http.StatusBadRequest, "invalid JSON")
		return
	}

	if err := h.Repo.UpdateProxyPool(id, updates); err != nil {
		handlerutil.WriteJSONError(w, http.StatusInternalServerError, err.Error())
		return
	}

	handlerutil.WriteJSON(w, http.StatusOK, map[string]any{"success": true})
}

// HandleDeleteProxyPool handles DELETE /api/proxy-pools/{id}.
// Upstream parity: refuse with 409 while connections are still bound to the pool.
func (h *DashboardHandler) HandleDeleteProxyPool(w http.ResponseWriter, r *http.Request) {
	id := getURLParam(r, "id")
	if id == "" {
		handlerutil.WriteJSONError(w, http.StatusBadRequest, "missing proxy pool id")
		return
	}

	if bound := h.countProxyPoolBindings()[id]; bound > 0 {
		detach := r.URL.Query().Get("detach") == "true" || r.URL.Query().Get("force") == "true"
		if !detach {
			handlerutil.WriteJSON(w, http.StatusConflict, map[string]any{
				"error":                "Proxy pool is currently in use",
				"boundConnectionCount": bound,
			})
			return
		}
		if _, err := h.Repo.DetachProxyPool(id); err != nil {
			handlerutil.WriteJSONError(w, http.StatusInternalServerError, err.Error())
			return
		}
	}

	if err := h.Repo.DeleteProxyPool(id); err != nil {
		handlerutil.WriteJSONError(w, http.StatusInternalServerError, err.Error())
		return
	}

	handlerutil.WriteJSON(w, http.StatusOK, map[string]any{"success": true})
}

// HandleTestProxyPool handles POST /api/proxy-pools/{id}/test.
func (h *DashboardHandler) HandleTestProxyPool(w http.ResponseWriter, r *http.Request) {
	id := getURLParam(r, "id")
	if id == "" {
		handlerutil.WriteJSONError(w, http.StatusBadRequest, "missing proxy pool id")
		return
	}

	pool, err := h.Repo.GetProxyPool(id)
	if err != nil || pool == nil {
		handlerutil.WriteJSONError(w, http.StatusNotFound, "proxy pool not found")
		return
	}

	targetURL := pool.NextURL()
	if targetURL == "" {
		h.writeProbeResult(w, id, false, 0, "no proxy URLs configured")
		return
	}

	// Upstream parity: relay-type pools (vercel/cloudflare/deno) are not HTTP
	// proxies but plain HTTPS endpoints that forward based on x-relay-*
	// headers. Dialing them via http.ProxyURL breaks with
	// "malformed HTTP status code", so they get the upstream relay test.
	if pool.IsEdgeRelay() {
		h.testRelayPool(w, r, id, targetURL, pool.RelayToken)
		return
	}

	proxyParsed, err := url.Parse(targetURL)
	if err != nil {
		h.writeProbeResult(w, id, false, 0, "invalid proxy URL format")
		return
	}

	tr := &http.Transport{
		Proxy:             http.ProxyURL(proxyParsed),
		DisableKeepAlives: true,
	}
	if strings.TrimSpace(pool.RelayToken) != "" {
		tr.ProxyConnectHeader = http.Header{"X-Relay-Auth": {strings.TrimSpace(pool.RelayToken)}}
	}
	defer tr.CloseIdleConnections()
	client := &http.Client{
		Transport: tr,
		Timeout:   5 * time.Second,
	}

	// Dual probe: some networks block Google, which would report a working
	// proxy as dead. Fall back to a Cloudflare endpoint before giving up. The
	// reported latency always belongs to the attempt that decided the
	// outcome, so a slow primary failure never inflates a fast fallback.
	ok, latencyMs, primaryErr := probeViaProxy(r.Context(), client, h.primaryProbeURL(), pool.RelayToken)
	if ok {
		h.writeProbeResult(w, id, true, latencyMs, "")
		return
	}

	ok, latencyMs, secondaryErr := probeViaProxy(r.Context(), client, h.secondaryProbeURL(), pool.RelayToken)
	if ok {
		h.writeProbeResult(w, id, true, latencyMs, "")
		return
	}

	h.writeProbeResult(w, id, false, 0, probeFailureMessage(primaryErr, secondaryErr))
}

// probeViaProxy runs one GET through the proxy and reports the round-trip
// latency of that single attempt.
func probeViaProxy(ctx context.Context, client *http.Client, probeURL, relayToken string) (ok bool, latencyMs int64, err error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, probeURL, nil)
	if err != nil {
		return false, 0, err
	}
	// CONNECT requests carry the token via ProxyConnectHeader; plain HTTP
	// absolute-form probes need it on the request itself.
	if strings.TrimSpace(relayToken) != "" && req.URL != nil && req.URL.Scheme == "http" {
		req.Header.Set("x-relay-auth", strings.TrimSpace(relayToken))
	}

	start := time.Now()
	resp, err := client.Do(req)
	if resp != nil && resp.Body != nil {
		_ = resp.Body.Close()
	}
	if err != nil {
		return false, 0, err
	}
	if resp.StatusCode >= 400 {
		return false, 0, fmt.Errorf("probe returned HTTP %d", resp.StatusCode)
	}
	return true, time.Since(start).Milliseconds(), nil
}

// probeFailureMessage prefers the fallback error, then the primary one, so a
// single reachable failure still explains itself.
func probeFailureMessage(primary, secondary error) string {
	if secondary != nil {
		return secondary.Error()
	}
	if primary != nil {
		return primary.Error()
	}
	return ""
}

// writeProbeResult persists the terminal test state of a pool and mirrors it
// into the response, so the dashboard can repaint one row without a refetch.
// A failed pool stores latency 0: an unmeasured value must not be mistaken for
// a measured fast one.
func (h *DashboardHandler) writeProbeResult(w http.ResponseWriter, id string, ok bool, latencyMs int64, errStr string) {
	status := "passed"
	if !ok {
		status = "failed"
		latencyMs = 0
		if errStr == "" {
			errStr = "connection timed out or failed"
		}
	}
	_ = h.Repo.SetProxyPoolStatus(id, status, latencyMs)

	body := map[string]any{"success": ok, "status": status, "latency": latencyMs}
	if !ok {
		body["error"] = errStr
	}
	handlerutil.WriteJSON(w, http.StatusOK, body)
}

// primaryProbeURL and secondaryProbeURL fall back to the package defaults so a
// handler built as a bare struct literal still probes real endpoints.
func (h *DashboardHandler) primaryProbeURL() string {
	if h.PrimaryProbeURL == "" {
		return DefaultPrimaryProbeURL
	}
	return h.PrimaryProbeURL
}

func (h *DashboardHandler) secondaryProbeURL() string {
	if h.SecondaryProbeURL == "" {
		return DefaultSecondaryProbeURL
	}
	return h.SecondaryProbeURL
}

// testRelayPool tests a deploy-relay pool (vercel/cloudflare/deno) the way
// upstream does: a plain GET to the relay URL with x-relay-target and
// x-relay-path headers (mirrors testVercelRelay in the Next.js dashboard).
func (h *DashboardHandler) testRelayPool(w http.ResponseWriter, r *http.Request, id, relayURL, relayToken string) {
	start := time.Now()
	finish := func(ok bool, errStr string) {
		latencyMs := time.Since(start).Milliseconds()
		status := "passed"
		var lastError any
		if !ok {
			status = "failed"
			lastError = errStr
			latencyMs = 0
		}
		_ = h.Repo.UpdateProxyPool(id, map[string]any{
			"testStatus":   status,
			"lastTestedAt": time.Now().UTC().Format(time.RFC3339),
			"lastError":    lastError,
			"latency":      latencyMs,
			"isActive":     ok,
		})
		body := map[string]any{"success": ok, "status": status, "latency": latencyMs}
		if !ok {
			body["error"] = errStr
		}
		handlerutil.WriteJSON(w, http.StatusOK, body)
	}

	tr := &http.Transport{
		DisableKeepAlives: true,
	}
	defer tr.CloseIdleConnections()
	client := &http.Client{
		Transport: tr,
		Timeout:   10 * time.Second,
	}
	// Probe a small set of well-known targets: httpbin.org/get first (the
	// upstream parity target), then Cloudflare trace and Google generate_204 so
	// a relay whose network blocks one target is not reported dead.
	targets := [][2]string{
		{"https://httpbin.org", "/get"},
		{"https://cloudflare.com", "/cdn-cgi/trace"},
		{"https://www.google.com", "/generate_204"},
	}
	lastErr := "relay test failed"
	for _, target := range targets {
		req, err := http.NewRequestWithContext(r.Context(), http.MethodGet, relayURL, nil)
		if err != nil {
			finish(false, "invalid relay URL format")
			return
		}
		req.Header.Set("x-relay-target", target[0])
		req.Header.Set("x-relay-path", target[1])
		if strings.TrimSpace(relayToken) != "" {
			req.Header.Set("x-relay-auth", strings.TrimSpace(relayToken))
		}
		resp, err := client.Do(req)
		if err != nil {
			msg := err.Error()
			var urlErr *url.Error
			if errors.As(err, &urlErr) && urlErr.Timeout() {
				msg = "Relay test timed out"
			}
			lastErr = msg
			continue
		}
		_ = resp.Body.Close()
		if resp.StatusCode >= 400 {
			lastErr = "relay test failed with status " + resp.Status
			continue
		}
		finish(true, "")
		return
	}
	finish(false, lastErr)
}
