package chat

import (
	"bytes"
	"context"
	json "encoding/json/v2"
	"fmt"
	"io"
	"math"
	"net"
	"net/http"
	"net/url"
	"os"
	"strconv"
	"strings"
	"sync"
	"time"

	"golang.org/x/sync/singleflight"

	"panrouter/proxy/internal/db"
	"panrouter/proxy/internal/log"
	"panrouter/proxy/internal/models"
	"panrouter/proxy/internal/providers"
	internalproxy "panrouter/proxy/internal/proxy"
)

const (
	agnesTriggerClassification   = "free_user_rate_limit"
	agnesRelayBasePort           = 3100
	agnesRelayMinPort            = 3101
	agnesRelayMaxPort            = 3164
	agnesCooldownDefaultPort     = 3210
	agnesCooldownDefaultSeconds  = 900
	agnesCooldownCacheCheckTTL   = 30 * time.Second
	agnesCooldownMaxEntries      = 128
	agnesCooldownHTTPTimeout     = 3 * time.Second
	agnesCooldownMaxResponseSize = 16 * 1024
	agnesAccountBlockSize        = 5
	agnesBriefBurstWaitCap       = 10 * time.Second
)

type agnesRelaysCooldownError struct {
	Until time.Time
}

func (e *agnesRelaysCooldownError) Error() string {
	if e != nil && !e.Until.IsZero() {
		return fmt.Sprintf("all Agnes relay pools are in cooldown until %s", e.Until.UTC().Format(time.RFC3339))
	}
	return "all Agnes relay pools are in cooldown"
}

func agnesCooldownUpstreamError(until time.Time) *upstreamError {
	retrySec := agnesCooldownDefaultSeconds
	if !until.IsZero() {
		if d := int(math.Ceil(time.Until(until).Seconds())); d > 0 {
			retrySec = d
		}
	}
	hdr := make(http.Header)
	hdr.Set("Retry-After", strconv.Itoa(retrySec))
	hdr.Set("Content-Type", "application/json")
	body, _ := json.Marshal(map[string]any{
		"error": map[string]any{
			"message": fmt.Sprintf("Agnes free-user rate limit active on assigned relay. Retry after %ds.", retrySec),
			"type":    "free_user_rate_limit",
			"code":    http.StatusTooManyRequests,
		},
	})
	return &upstreamError{
		StatusCode: http.StatusTooManyRequests,
		Body:       body,
		Header:     hdr,
	}
}

type agnesRelayEntry struct {
	cooldownUntil time.Time
	lastChecked   time.Time
}

type agnesCooldownStore struct {
	client *http.Client
	now    func() time.Time
	mu     sync.Mutex
	items  map[string]agnesRelayEntry
	sf     singleflight.Group
}

func newAgnesCooldownStore() *agnesCooldownStore {
	return &agnesCooldownStore{
		client: &http.Client{
			Transport: internalproxy.NewDirectSafeTransport(),
			Timeout:   agnesCooldownHTTPTimeout,
			CheckRedirect: func(*http.Request, []*http.Request) error {
				return http.ErrUseLastResponse
			},
		},
		now:   time.Now,
		items: make(map[string]agnesRelayEntry),
	}
}

func (h *ChatHandler) getAgnesCooldownStore() *agnesCooldownStore {
	if h == nil {
		return nil
	}
	h.agnesCooldownMu.Lock()
	defer h.agnesCooldownMu.Unlock()
	if h.agnesCooldown == nil {
		h.agnesCooldown = newAgnesCooldownStore()
	}
	return h.agnesCooldown
}

func agnesTriggerToken(settings *db.SettingsData) string {
	token := strings.TrimSpace(os.Getenv("AGNES_TRIGGER_TOKEN"))
	if token == "" && settings != nil {
		token = strings.TrimSpace(settings.AgnesTriggerToken)
	}
	if len(token) < 32 || strings.ContainsAny(token, "\r\n") {
		return ""
	}
	return token
}

func isTailscaleIPv4(host string) (net.IP, bool) {
	ip := net.ParseIP(strings.TrimSpace(host))
	if ip == nil {
		return nil, false
	}
	ip4 := ip.To4()
	if ip4 == nil {
		return nil, false
	}
	return ip4, ip4[0] == 100 && ip4[1] >= 64 && ip4[1] <= 127
}

func resolveAgnesCooldownTarget(pool *db.ProxyPool, settings *db.SettingsData) (endpoint string, relay int, ok bool) {
	if pool == nil || len(pool.URLs) == 0 {
		return "", 0, false
	}
	var parsedProxy *url.URL
	for _, rawURL := range pool.URLs {
		u, err := url.Parse(strings.TrimSpace(rawURL))
		if err != nil || u.Host == "" {
			continue
		}
		portNum, err := strconv.Atoi(u.Port())
		if err != nil || portNum < agnesRelayMinPort || portNum > agnesRelayMaxPort {
			continue
		}
		parsedProxy = u
		relay = portNum - agnesRelayBasePort
		break
	}
	if parsedProxy == nil || relay < 1 {
		return "", 0, false
	}

	override := strings.TrimSpace(os.Getenv("AGNES_COOLDOWN_URL"))
	if override == "" && settings != nil {
		override = strings.TrimSpace(settings.AgnesCooldownURL)
	}
	if override != "" {
		u, err := url.Parse(override)
		if err != nil || (u.Scheme != "http" && u.Scheme != "https") || u.Host == "" {
			return "", 0, false
		}
		return strings.TrimRight(override, "/"), relay, true
	}

	ip4, isTS := isTailscaleIPv4(parsedProxy.Hostname())
	if !isTS {
		return "", 0, false
	}
	return fmt.Sprintf("http://%s:%d", ip4.String(), agnesCooldownDefaultPort), relay, true
}

func agnesRelayCacheKey(endpoint string, relay int) string {
	return endpoint + "|" + strconv.Itoa(relay)
}

func (s *agnesCooldownStore) setEntryLocked(key string, entry agnesRelayEntry) {
	if len(s.items) >= agnesCooldownMaxEntries {
		if _, exists := s.items[key]; !exists {
			now := s.now()
			var victim string
			var oldest time.Time
			for k, v := range s.items {
				if !v.cooldownUntil.IsZero() && !v.cooldownUntil.After(now) {
					victim = k
					break
				}
				if victim == "" || v.lastChecked.Before(oldest) {
					victim = k
					oldest = v.lastChecked
				}
			}
			if victim != "" {
				delete(s.items, victim)
			}
		}
	}
	s.items[key] = entry
}

func (s *agnesCooldownStore) isCoolingDown(ctx context.Context, endpoint string, relay int, token string) (time.Time, bool) {
	if s == nil || endpoint == "" || relay < 1 || token == "" {
		return time.Time{}, false
	}
	key := agnesRelayCacheKey(endpoint, relay)
	now := s.now()

	s.mu.Lock()
	entry, found := s.items[key]
	s.mu.Unlock()

	if found {
		if entry.cooldownUntil.After(now) {
			return entry.cooldownUntil, true
		}
		if !entry.lastChecked.IsZero() && now.Sub(entry.lastChecked) < agnesCooldownCacheCheckTTL {
			return time.Time{}, false
		}
	}

	res, _, _ := s.sf.Do("get|"+key, func() (any, error) {
		until, active := s.fetchState(ctx, endpoint, relay, token)
		checkNow := s.now()
		s.mu.Lock()
		if active && until.After(checkNow) {
			s.setEntryLocked(key, agnesRelayEntry{cooldownUntil: until, lastChecked: checkNow})
		} else {
			s.setEntryLocked(key, agnesRelayEntry{lastChecked: checkNow})
		}
		s.mu.Unlock()
		return agnesRelayEntry{cooldownUntil: until, lastChecked: checkNow}, nil
	})
	if got, ok := res.(agnesRelayEntry); ok && got.cooldownUntil.After(s.now()) {
		return got.cooldownUntil, true
	}
	return time.Time{}, false
}

func (s *agnesCooldownStore) fetchState(ctx context.Context, endpoint string, relay int, token string) (time.Time, bool) {
	reqCtx := internalproxy.WithAllowPrivateNetworking(ctx)
	reqCtx, cancel := context.WithTimeout(reqCtx, agnesCooldownHTTPTimeout)
	defer cancel()

	target := fmt.Sprintf("%s/v1/agnes/cooldown?relay=%d", endpoint, relay)
	req, err := http.NewRequestWithContext(reqCtx, http.MethodGet, target, nil)
	if err != nil {
		return time.Time{}, false
	}
	req.Header.Set("Authorization", "Bearer "+token)

	resp, err := s.client.Do(req)
	if err != nil {
		log.Warn("agnes_cooldown", "status read failed", "relay", relay, "error", err)
		return time.Time{}, false
	}
	defer resp.Body.Close()

	body, _ := io.ReadAll(io.LimitReader(resp.Body, agnesCooldownMaxResponseSize))
	if resp.StatusCode != http.StatusOK {
		log.Warn("agnes_cooldown", "unexpected status on read", "relay", relay, "status", resp.StatusCode)
		return time.Time{}, false
	}
	var parsed struct {
		Active     bool `json:"active"`
		RetryAfter int  `json:"retryAfter"`
	}
	if err := json.Unmarshal(body, &parsed); err != nil {
		return time.Time{}, false
	}
	if !parsed.Active || parsed.RetryAfter <= 0 {
		return time.Time{}, false
	}
	return s.now().Add(time.Duration(parsed.RetryAfter) * time.Second), true
}

func (s *agnesCooldownStore) reportFreeUserRateLimit(ctx context.Context, endpoint string, relay int, token string) (until time.Time, retryAfter int, reported bool) {
	if s == nil || endpoint == "" || relay < 1 || token == "" {
		return time.Time{}, 0, false
	}
	key := agnesRelayCacheKey(endpoint, relay)
	now := s.now()

	s.mu.Lock()
	if existing, ok := s.items[key]; ok && existing.cooldownUntil.After(now) {
		s.mu.Unlock()
		secs := int(math.Ceil(existing.cooldownUntil.Sub(now).Seconds()))
		return existing.cooldownUntil, secs, false
	}
	s.mu.Unlock()

	payload, err := json.Marshal(map[string]any{
		"relay":          relay,
		"classification": agnesTriggerClassification,
	})
	if err != nil {
		return time.Time{}, 0, false
	}

	reqCtx := internalproxy.WithAllowPrivateNetworking(ctx)
	reqCtx, cancel := context.WithTimeout(reqCtx, agnesCooldownHTTPTimeout)
	defer cancel()

	req, err := http.NewRequestWithContext(reqCtx, http.MethodPost, endpoint+"/v1/agnes/cooldown", bytes.NewReader(payload))
	if err != nil {
		return time.Time{}, 0, false
	}
	req.Header.Set("Authorization", "Bearer "+token)
	req.Header.Set("Content-Type", "application/json")

	resp, err := s.client.Do(req)
	if err != nil {
		log.Warn("agnes_cooldown", "signal post failed", "relay", relay, "error", err)
		return time.Time{}, 0, false
	}
	defer resp.Body.Close()

	body, _ := io.ReadAll(io.LimitReader(resp.Body, agnesCooldownMaxResponseSize))
	switch resp.StatusCode {
	case http.StatusAccepted:
		var parsed struct {
			RetryAfter int `json:"retryAfter"`
		}
		_ = json.Unmarshal(body, &parsed)
		secs := parsed.RetryAfter
		if secs <= 0 {
			secs = agnesCooldownDefaultSeconds
		}
		now = s.now()
		until = now.Add(time.Duration(secs) * time.Second)
		s.mu.Lock()
		s.setEntryLocked(key, agnesRelayEntry{cooldownUntil: until, lastChecked: now})
		s.mu.Unlock()
		return until, secs, true

	case http.StatusTooManyRequests:
		secs := parseRetryAfterSeconds(resp.Header.Get("Retry-After"))
		if secs <= 0 {
			var parsed struct {
				RetryAfter int `json:"retryAfter"`
			}
			_ = json.Unmarshal(body, &parsed)
			secs = parsed.RetryAfter
		}
		if secs <= 0 {
			secs = agnesCooldownDefaultSeconds
		}
		now = s.now()
		until = now.Add(time.Duration(secs) * time.Second)
		s.mu.Lock()
		s.setEntryLocked(key, agnesRelayEntry{cooldownUntil: until, lastChecked: now})
		s.mu.Unlock()
		return until, secs, false

	default:
		log.Warn("agnes_cooldown", "signal rejected by endpoint", "relay", relay, "status", resp.StatusCode)
		return time.Time{}, 0, false
	}
}

func parseRetryAfterSeconds(header string) int {
	val, err := strconv.Atoi(strings.TrimSpace(header))
	if err != nil || val <= 0 {
		return 0
	}
	return val
}

func (h *ChatHandler) agnesSettingsAndToken() (*db.SettingsData, string) {
	var settings *db.SettingsData
	if h != nil && h.Repo != nil {
		if loaded, err := h.Repo.GetSettings(); err == nil {
			settings = loaded
		}
	}
	return settings, agnesTriggerToken(settings)
}

func (h *ChatHandler) agnesPoolCooldownUntil(ctx context.Context, poolID string) (time.Time, bool) {
	if h == nil || h.Repo == nil || poolID == "" {
		return time.Time{}, false
	}
	settings, token := h.agnesSettingsAndToken()
	if token == "" {
		return time.Time{}, false
	}
	pool, err := h.Repo.GetProxyPool(poolID)
	if err != nil || pool == nil || !pool.IsActive {
		return time.Time{}, false
	}
	endpoint, relay, ok := resolveAgnesCooldownTarget(pool, settings)
	if !ok {
		return time.Time{}, false
	}
	return h.getAgnesCooldownStore().isCoolingDown(ctx, endpoint, relay, token)
}

func (h *ChatHandler) reportAgnesFreeUserRateLimit(ctx context.Context, poolID string) (until time.Time, retryAfter int, reported bool) {
	if h == nil || h.Repo == nil || poolID == "" {
		return time.Time{}, 0, false
	}
	settings, token := h.agnesSettingsAndToken()
	if token == "" {
		return time.Time{}, 0, false
	}
	pool, err := h.Repo.GetProxyPool(poolID)
	if err != nil || pool == nil {
		return time.Time{}, 0, false
	}
	endpoint, relay, ok := resolveAgnesCooldownTarget(pool, settings)
	if !ok {
		return time.Time{}, 0, false
	}
	return h.getAgnesCooldownStore().reportFreeUserRateLimit(ctx, endpoint, relay, token)
}

func connPinnedProxyPoolID(conn *models.ProviderConnection) string {
	if conn == nil || conn.Data == "" {
		return ""
	}
	var parsed struct {
		ProxyPoolID          string         `json:"proxyPoolId"`
		ProviderSpecificData map[string]any `json:"providerSpecificData"`
	}
	if err := json.Unmarshal([]byte(conn.Data), &parsed); err != nil {
		return ""
	}
	if parsed.ProxyPoolID != "" && parsed.ProxyPoolID != "__none__" {
		return parsed.ProxyPoolID
	}
	if parsed.ProviderSpecificData != nil {
		if id, ok := parsed.ProviderSpecificData["proxyPoolId"].(string); ok && id != "" && id != "__none__" {
			return id
		}
	}
	return ""
}

// agnesBlockPoolMap assigns active, non-banned, unpinned Agnes connections to
// Agnes-scoped proxy pools in contiguous 5-account blocks (AAAAA BBBBB ...)
// derived from each connection's priority number (priority 1-5 -> pool 1,
// 6-10 -> pool 2, 11-15 -> pool 1, ...). Connections without a priority fall
// back to their sequential position in DB priority order.
func (h *ChatHandler) agnesBlockPoolMap(provider string) map[string]string {
	if h == nil || h.Repo == nil || providers.ResolveAlias(provider) != "agnes" {
		return nil
	}
	scopedPools := h.Repo.ActiveScopedPoolIDs("agnes")
	if len(scopedPools) == 0 {
		return nil
	}
	conns, err := h.Repo.GetProviderConnections(provider, true)
	if err != nil || len(conns) == 0 {
		return nil
	}
	now := time.Now()
	out := make(map[string]string, len(conns))
	fallbackIdx := 0
	for _, c := range conns {
		if c == nil || c.IsActive != 1 {
			continue
		}
		if _, _, banned := db.ConnectionBannedUntilAt(c.Data, now); banned {
			continue
		}
		if connPinnedProxyPoolID(c) != "" {
			continue
		}
		blockIdx := fallbackIdx
		if c.Priority != nil && *c.Priority > 0 {
			blockIdx = (*c.Priority - 1) / agnesAccountBlockSize
		}
		out[c.ID] = scopedPools[blockIdx%len(scopedPools)]
		fallbackIdx++
	}
	return out
}

func effectiveAgnesPoolForConn(conn *models.ProviderConnection, blockPools map[string]string) string {
	if conn == nil {
		return ""
	}
	if pinned := connPinnedProxyPoolID(conn); pinned != "" {
		return pinned
	}
	if blockPools != nil {
		return blockPools[conn.ID]
	}
	return ""
}

func (h *ChatHandler) agnesConnectionRelayCooldownUntil(ctx context.Context, provider string, conn *models.ProviderConnection) (time.Time, bool) {
	return h.agnesConnectionRelayCooldownUntilWithBlocks(ctx, provider, conn, nil)
}

func (h *ChatHandler) agnesConnectionRelayCooldownUntilWithBlocks(ctx context.Context, provider string, conn *models.ProviderConnection, blockPools map[string]string) (time.Time, bool) {
	if providers.ResolveAlias(provider) != "agnes" || conn == nil {
		return time.Time{}, false
	}
	poolID := connPinnedProxyPoolID(conn)
	if poolID == "" {
		if blockPools == nil {
			blockPools = h.agnesBlockPoolMap(provider)
		}
		poolID = blockPools[conn.ID]
	}
	if poolID == "" {
		return time.Time{}, false
	}
	return h.agnesPoolCooldownUntil(ctx, poolID)
}

func (h *ChatHandler) effectiveConnectionPoolID(connID, provider string) string {
	if h == nil || h.Repo == nil {
		return ""
	}
	if connID != "" {
		if conn, err := h.Repo.GetProviderConnectionByID(connID); err == nil && conn != nil {
			if poolID := connPinnedProxyPoolID(conn); poolID != "" {
				return poolID
			}
			if blockPools := h.agnesBlockPoolMap(provider); blockPools != nil {
				if poolID := blockPools[conn.ID]; poolID != "" {
					return poolID
				}
			}
		}
	}
	return h.ResolveProviderProxyPoolID(provider)
}

// agnesShortestBurstWait returns the shortest wait <= agnesBriefBurstWaitCap
// among non-banned Agnes connections whose relay is healthy and not excluded,
// and whose block is a brief burst cooldown (not daily quota exhaustion).
func (h *ChatHandler) agnesShortestBurstWait(ctx context.Context, provider, model string, conns []*models.ProviderConnection, blockPools map[string]string, excludedPools map[string]bool) (time.Duration, bool) {
	if providers.ResolveAlias(provider) != "agnes" || len(conns) == 0 {
		return 0, false
	}
	now := time.Now()
	var shortest time.Duration
	for _, c := range conns {
		if c == nil {
			continue
		}
		if _, _, banned := db.ConnectionBannedUntilAt(c.Data, now); banned {
			continue
		}
		if db.ConnectionRequiresReauth(c.Data) {
			if until, ok := db.ConnectionOAuthLockUntil(c.Data); ok && until.After(now) {
				continue
			}
		}
		if poolID := effectiveAgnesPoolForConn(c, blockPools); poolID != "" {
			if excludedPools != nil && excludedPools[poolID] {
				continue
			}
			if _, cooling := h.agnesPoolCooldownUntil(ctx, poolID); cooling {
				continue
			}
		}
		var candWait time.Duration
		if until, ok := db.ConnectionBlockedUntil(c.Data); ok && until.After(now) {
			candWait = until.Sub(now)
		}
		if blocked, lockUntil := h.connectionModelBlockedUntil(c, provider, model); blocked {
			if lockUntil.IsZero() {
				continue
			}
			if rem := lockUntil.Sub(now); rem > candWait {
				candWait = rem
			}
		}
		if candWait <= 0 || candWait > agnesBriefBurstWaitCap {
			continue
		}
		if shortest == 0 || candWait < shortest {
			shortest = candWait
		}
	}
	return shortest, shortest > 0
}
