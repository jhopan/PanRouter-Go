package db

import (
	"crypto/rand"
	"database/sql"
	json "encoding/json/v2"
	"fmt"
	"net/url"
	"sort"
	"strings"
	"sync/atomic"
	"time"

	"panrouter/proxy/internal/handlerutil"
	"panrouter/proxy/internal/providers"
)

// ProxyPool represents a pool of proxy URLs for routing requests.
type ProxyPool struct {
	ID            string   `json:"id"`
	Name          string   `json:"name"`
	IsActive      bool     `json:"isActive"`
	URLs          []string `json:"urls"`
	Strategy      string   `json:"strategy"` // "round-robin" or "random"
	Type          string   `json:"type"`     // "http", "vercel", "cloudflare", "deno", "netlify"
	NoProxy       string   `json:"noProxy"`
	StrictProxy   bool     `json:"strictProxy"`
	Priority      int      `json:"priority,omitempty"`
	ProviderScope string   `json:"providerScope,omitempty"`
	// RelayToken is the per-pool x-relay-auth secret. It is runtime-only and
	// never serialized; API responses expose hasRelayToken instead.
	RelayToken string `json:"-"`
	index      uint64 // atomic counter for round-robin
}

type activePoolEntry struct {
	ID            string
	ProviderScope string
	Priority      int
	CreatedAt     string
}

// NormalizePoolProviderScope canonicalizes a pool's optional providerScope
// (empty means shared across all providers).
func NormalizePoolProviderScope(scope string) string {
	trimmed := strings.ToLower(strings.TrimSpace(scope))
	if trimmed == "" || trimmed == "all" || trimmed == "__all__" {
		return ""
	}
	return providers.ResolveAlias(trimmed)
}

// PoolVisibleForProvider reports whether a pool with poolScope may be used by
// provider (empty scope is visible to every provider).
func PoolVisibleForProvider(poolScope, provider string) bool {
	normScope := NormalizePoolProviderScope(poolScope)
	if normScope == "" {
		return true
	}
	if strings.TrimSpace(provider) == "" {
		return false
	}
	return normScope == providers.ResolveAlias(strings.ToLower(strings.TrimSpace(provider)))
}

// IsEdgeRelay reports whether a pool is an edge relay (vercel/cloudflare/deno/
// netlify) rather than a dialable HTTP proxy. A relay is an ordinary HTTPS
// endpoint that forwards to whichever upstream the x-relay-target / x-relay-path
// headers name, so it must never be dialed with http.ProxyURL — that produces
// "malformed HTTP status code".
//
// A pool typed "http" (or with no type) whose URL sits on a known edge platform
// is still a relay: those hosts answer HTTP requests, not CONNECT tunnels, so a
// pasted relay URL created with the wrong type would otherwise be dialed as a
// proxy and every request would fail. The URL host decides in that case, which is
// what keeps this predicate and the pool's actual transport from disagreeing.
//
// One predicate for all four platforms: they share a contract, so a fifth edge
// runtime belongs here rather than in every caller's own list.
func (p *ProxyPool) IsEdgeRelay() bool {
	if p == nil {
		return false
	}
	switch p.Type {
	case "vercel", "cloudflare", "deno", "netlify":
		return true
	case "", "http":
		for _, u := range p.URLs {
			if IsEdgeRelayURL(u) {
				return true
			}
		}
		return false
	default:
		return false
	}
}

// IsEdgeRelayURL reports whether a URL is hosted on a platform that serves edge
// relays rather than CONNECT proxies (Vercel, Cloudflare Workers, Deno Deploy,
// Netlify Functions). It exists so a relay URL pasted into a pool declared as a
// plain HTTP proxy is recognised for what it is before any dial.
func IsEdgeRelayURL(rawURL string) bool {
	u, err := url.Parse(strings.TrimSpace(rawURL))
	if err != nil {
		return false
	}
	host := strings.ToLower(u.Hostname())
	for _, suffix := range []string{"vercel.app", "workers.dev", "deno.dev", "netlify.app"} {
		if host == suffix || strings.HasSuffix(host, "."+suffix) {
			return true
		}
	}
	return strings.HasSuffix(strings.ToLower(u.Path), "/.netlify/functions/relay")
}

// invalidateActivePoolIDs drops this Repo's rotation candidate cache. It
// stores a typed nil pointer rather than a nil slice: a nil slice asserts to
// []string successfully, which would leave the cache permanently empty.
func (r *Repo) invalidateActivePoolIDs() {
	r.activePoolEntries.Store((*[]activePoolEntry)(nil))
}

// GetProxyPool reads a proxy pool from the proxyPools table.
func (r *Repo) GetProxyPool(poolID string) (*ProxyPool, error) {
	var data string
	var isActive sql.NullInt64
	err := r.db.QueryRow(
		`SELECT data, isActive FROM proxyPools WHERE id = ?`, poolID,
	).Scan(&data, &isActive)
	if err != nil {
		return nil, fmt.Errorf("proxy pool %s: %w", poolID, err)
	}

	var raw map[string]any
	if err := json.Unmarshal([]byte(data), &raw); err != nil {
		return nil, fmt.Errorf("parse pool data: %w", err)
	}

	pool := &ProxyPool{
		ID:       poolID,
		IsActive: isActive.Int64 == 1,
		Name:     handlerutil.GetString(raw, "name"),
		Strategy: handlerutil.GetString(raw, "strategy"),
	}

	if urls, ok := raw["urls"].([]any); ok {
		for _, u := range urls {
			if s, ok := u.(string); ok && s != "" {
				pool.URLs = append(pool.URLs, s)
			}
		}
	}
	if len(pool.URLs) == 0 {
		if singleURL := handlerutil.GetString(raw, "proxyUrl"); singleURL != "" {
			pool.URLs = append(pool.URLs, singleURL)
		}
	}

	pool.Type = handlerutil.GetString(raw, "type")
	if pool.Type == "" {
		pool.Type = "http"
	}
	pool.NoProxy = handlerutil.GetString(raw, "noProxy")
	pool.ProviderScope = NormalizePoolProviderScope(handlerutil.GetString(raw, "providerScope"))
	if sp, ok := raw["strictProxy"].(bool); ok {
		pool.StrictProxy = sp
	}
	if p, ok := raw["priority"].(float64); ok {
		pool.Priority = int(p)
	}

	if pool.Strategy == "" {
		pool.Strategy = "round-robin"
	}
	wrapped, ciphertext := r.proxyPoolSecretPair(poolID)
	pool.RelayToken = r.openProxyPoolToken(raw, wrapped, ciphertext)

	if cached, ok := r.proxyPoolCache.Load(poolID); ok {
		if pool, ok := cached.(*ProxyPool); ok {
			return pool, nil
		}
	}
	// Store the freshly-read pool. If another goroutine won the race, return
	// its value instead of overwriting — never mutate a value in the cache,
	// since concurrent readers use it lock-free via NextURL.
	actual, _ := r.proxyPoolCache.LoadOrStore(poolID, pool)
	if pool, ok := actual.(*ProxyPool); ok {
		return pool, nil
	}
	return pool, nil
}

// NextURL returns the next proxy URL using round-robin selection.
func (p *ProxyPool) NextURL() string {
	if len(p.URLs) == 0 {
		return ""
	}
	idx := atomic.AddUint64(&p.index, 1)
	return p.URLs[idx%uint64(len(p.URLs))]
}

// ProxyPoolData is the JSON payload stored in the proxyPools.data column for
// deploy-type pools. Field order matches what the Next.js dashboard writes so
// the shared DB stays byte-compatible.
type ProxyPoolData struct {
	Name          string   `json:"name"`
	ProxyURL      string   `json:"proxyUrl"`
	URLs          []string `json:"urls,omitempty"`
	NoProxy       string   `json:"noProxy"`
	Type          string   `json:"type"`
	StrictProxy   bool     `json:"strictProxy"`
	Priority      int      `json:"priority,omitzero"`
	ProviderScope string   `json:"providerScope,omitempty"`
	LastTestedAt  *string  `json:"lastTestedAt"`
	LastError     *string  `json:"lastError"`
	// RelayToken is write-only: sealed into the proxyPools token columns (or
	// legacy plaintext when the vault is disabled) and never marshaled here.
	RelayToken string `json:"-"`
}

// InsertProxyPool inserts a new proxy pool row and returns the pool object in
// the same shape as the dashboard's createProxyPool result.
func (r *Repo) InsertProxyPool(d ProxyPoolData) (map[string]any, error) {
	d.ProviderScope = NormalizePoolProviderScope(d.ProviderScope)
	id := randomID()
	now := time.Now().UTC().Format(time.RFC3339)
	dataBytes, err := json.Marshal(d)
	if err != nil {
		return nil, fmt.Errorf("marshal pool data: %w", err)
	}
	dataMap := map[string]any{}
	if err := json.Unmarshal(dataBytes, &dataMap); err != nil {
		return nil, fmt.Errorf("unmarshal pool data: %w", err)
	}
	wrapped, ciphertext, plaintext := "", "", ""
	hasToken := strings.TrimSpace(d.RelayToken) != ""
	if hasToken {
		if err := r.ensureProxyPoolSecretColumns(); err != nil {
			return nil, err
		}
		wrapped, ciphertext, plaintext, err = r.sealProxyPoolToken(d.RelayToken)
		if err != nil {
			return nil, err
		}
		dataMap["hasRelayToken"] = true
		if plaintext != "" {
			dataMap["relayToken"] = plaintext
		}
		dataBytes, err = json.Marshal(dataMap)
		if err != nil {
			return nil, fmt.Errorf("marshal pool data: %w", err)
		}
	}
	if ciphertext != "" {
		_, err = r.db.Exec(
			`INSERT INTO proxyPools (id, isActive, testStatus, data, createdAt, updatedAt, relayTokenWrappedDEK, relayTokenCiphertext) VALUES (?, ?, ?, ?, ?, ?, ?, ?)`,
			id, 1, "unknown", string(dataBytes), now, now, wrapped, ciphertext,
		)
	} else {
		_, err = r.db.Exec(
			`INSERT INTO proxyPools (id, isActive, testStatus, data, createdAt, updatedAt) VALUES (?, ?, ?, ?, ?, ?)`,
			id, 1, "unknown", string(dataBytes), now, now,
		)
	}
	if err != nil {
		return nil, fmt.Errorf("insert proxy pool: %w", err)
	}
	r.invalidateActivePoolIDs()
	out := map[string]any{
		"id":            id,
		"name":          d.Name,
		"proxyUrl":      d.ProxyURL,
		"noProxy":       d.NoProxy,
		"type":          d.Type,
		"strictProxy":   d.StrictProxy,
		"isActive":      true,
		"testStatus":    "unknown",
		"hasRelayToken": hasToken,
		"lastTestedAt":  nil,
		"lastError":     nil,
		"createdAt":     now,
		"updatedAt":     now,
	}
	if len(d.URLs) > 0 {
		out["urls"] = d.URLs
	}
	if d.ProviderScope != "" {
		out["providerScope"] = d.ProviderScope
	}
	if d.Priority > 0 {
		out["priority"] = d.Priority
	}
	return out, nil
}

// randomID returns a random hex id (uuid-shaped, like the dashboard's uuidv4).
func randomID() string {
	b := make([]byte, 16)
	if _, err := rand.Read(b); err != nil {
		return fmt.Sprintf("pool-%d", time.Now().UnixNano())
	}
	return fmt.Sprintf("%x", b)
}

// ListProxyPools returns all proxy pools with their data unpacked.
//
// testStatus is nullable in the shared schema and this database is written by
// both dashboards, so a pool row can legitimately carry NULL there. Scanning it
// as a plain string would fail the whole read and blank the tab over one pool
// that has simply never been probed; the missing value reads as "" here. Any
// other scan failure still aborts: that is a broken read, not an absent value.
func (r *Repo) ListProxyPools() ([]map[string]any, error) {
	rows, err := r.db.Query(`SELECT id, isActive, testStatus, data, createdAt, updatedAt FROM proxyPools ORDER BY createdAt DESC`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()

	var list []map[string]any
	for rows.Next() {
		var id, dataStr, createdAt, updatedAt string
		var isActiveInt int
		var testStatus sql.NullString
		if err := rows.Scan(&id, &isActiveInt, &testStatus, &dataStr, &createdAt, &updatedAt); err != nil {
			return nil, fmt.Errorf("scan proxyPools: %w", err)
		}
		var poolData map[string]any
		if err := json.Unmarshal([]byte(dataStr), &poolData); err != nil {
			poolData = make(map[string]any)
		}
		poolData["id"] = id
		poolData["isActive"] = (isActiveInt == 1)
		poolData["testStatus"] = testStatus.String
		poolData["createdAt"] = createdAt
		poolData["updatedAt"] = updatedAt
		redactProxyPoolMap(poolData)
		list = append(list, poolData)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("iterate proxyPools: %w", err)
	}
	if list == nil {
		list = []map[string]any{}
	}
	return list, nil
}

// ActivePoolIDs returns the ids of every active pool that carries a URL, in
// creation order. Proxy rotation picks from this list, so it is cached: the
// list is read on the forwarding hot path and changes only when a pool is
// written. Every mutation below drops the cache, so a stale entry cannot
// outlive a change to the pool table.
//
// The cache is per-Repo rather than package state because the answer belongs
// to one database: two Repos over different handles would otherwise read each
// other's pools.
func (r *Repo) activePoolList() []activePoolEntry {
	// A cached-but-nil pointer means invalidated: dereferencing it would panic,
	// so both the empty list and the miss fall through to a fresh read.
	if cached, ok := r.activePoolEntries.Load().(*[]activePoolEntry); ok && cached != nil {
		return *cached
	}
	entries := r.queryActivePoolEntries()
	r.activePoolEntries.Store(&entries)
	return entries
}

// ActivePoolIDs returns the ids of every active pool that carries a URL and is
// not scoped to a single provider, in creation order.
func (r *Repo) ActivePoolIDs() []string {
	entries := r.activePoolList()
	ids := make([]string, 0, len(entries))
	for _, e := range entries {
		if e.ProviderScope == "" {
			ids = append(ids, e.ID)
		}
	}
	return ids
}

// ActivePoolIDsForProvider returns active pool ids usable by provider,
// excluding pools scoped to other providers.
func (r *Repo) ActivePoolIDsForProvider(provider string) []string {
	entries := r.activePoolList()
	ids := make([]string, 0, len(entries))
	for _, e := range entries {
		if PoolVisibleForProvider(e.ProviderScope, provider) {
			ids = append(ids, e.ID)
		}
	}
	return ids
}

// ActiveScopedPoolIDs returns active pool ids explicitly scoped to provider
// (in creation order). Shared unscoped pools are excluded.
func (r *Repo) ActiveScopedPoolIDs(provider string) []string {
	target := NormalizePoolProviderScope(provider)
	if target == "" {
		return nil
	}
	entries := r.activePoolList()
	ids := make([]string, 0, len(entries))
	for _, e := range entries {
		if e.ProviderScope == target {
			ids = append(ids, e.ID)
		}
	}
	return ids
}

// queryActivePoolEntries reads the candidate list straight from the table. The
// filter runs in SQL and the payload decodes into a typed struct, so a database
// holding many pools does not pay for rows rotation can never pick.
func (r *Repo) queryActivePoolEntries() []activePoolEntry {
	rows, err := r.db.Query(`SELECT id, data, createdAt FROM proxyPools WHERE isActive = 1 ORDER BY createdAt`)
	if err != nil {
		return nil
	}
	defer rows.Close()

	var entries []activePoolEntry
	for rows.Next() {
		var id, data, createdAt string
		if err := rows.Scan(&id, &data, &createdAt); err != nil {
			continue
		}
		var payload struct {
			ProxyURL      string   `json:"proxyUrl"`
			URLs          []string `json:"urls"`
			ProviderScope string   `json:"providerScope"`
			Priority      int      `json:"priority"`
		}
		if err := json.Unmarshal([]byte(data), &payload); err != nil {
			continue
		}
		if poolPayloadHasURL(payload.ProxyURL, payload.URLs) {
			entries = append(entries, activePoolEntry{
				ID:            id,
				ProviderScope: NormalizePoolProviderScope(payload.ProviderScope),
				Priority:      payload.Priority,
				CreatedAt:     createdAt,
			})
		}
	}
	sort.SliceStable(entries, func(i, j int) bool {
		pi, pj := entries[i].Priority, entries[j].Priority
		if pi > 0 || pj > 0 {
			if pi == 0 {
				return false
			}
			if pj == 0 {
				return true
			}
			if pi != pj {
				return pi < pj
			}
		}
		if entries[i].CreatedAt != entries[j].CreatedAt {
			return entries[i].CreatedAt < entries[j].CreatedAt
		}
		return entries[i].ID < entries[j].ID
	})
	return entries
}

// poolPayloadHasURL reports whether a pool carries at least one URL. A pool
// without one cannot serve a request, so rotation must not select it — that
// would hand a share of the traffic to a pool the resolver then refuses.
func poolPayloadHasURL(proxyURL string, urls []string) bool {
	if strings.TrimSpace(proxyURL) != "" {
		return true
	}
	for _, u := range urls {
		if strings.TrimSpace(u) != "" {
			return true
		}
	}
	return false
}

// IsProxyPoolRotation reports whether a saved value means "rotate across the
// active pools". Only the two values the provider card offers are accepted: it
// writes exactly `round-robin` and `random`. `sticky` is deliberately not
// accepted — it is a connection-rotation value, and taking it here used to
// serve round-robin, promising an affinity this rotation does not keep.
func IsProxyPoolRotation(s string) bool {
	switch strings.ToLower(strings.TrimSpace(s)) {
	case "round-robin", "roundrobin", "random":
		return true
	}
	return false
}

// DeleteProxyPool removes a proxy pool by id.
func (r *Repo) DeleteProxyPool(id string) error {
	_, err := r.db.Exec(`DELETE FROM proxyPools WHERE id = ?`, id)
	r.proxyPoolCache.Delete(id)
	r.invalidateActivePoolIDs()
	return err
}

// DetachProxyPool removes every binding to pool id: proxyPoolId and
// providerSpecificData.proxyPoolId on connections, plus provider strategy
// pins. Returns the number of connections unbound.
func (r *Repo) DetachProxyPool(id string) (int, error) {
	id = strings.TrimSpace(id)
	if id == "" {
		return 0, nil
	}
	tx, err := r.db.Begin()
	if err != nil {
		return 0, fmt.Errorf("begin detach proxy pool: %w", err)
	}
	defer func() { _ = tx.Rollback() }()

	rows, err := tx.Query(`SELECT id, data FROM providerConnections`)
	if err != nil {
		return 0, fmt.Errorf("query connections for detach: %w", err)
	}
	type connRow struct {
		id   string
		data string
	}
	var updates []connRow
	for rows.Next() {
		var idScan string
		var dataScan sql.NullString
		if scanErr := rows.Scan(&idScan, &dataScan); scanErr != nil {
			_ = rows.Close()
			return 0, fmt.Errorf("scan connection for detach: %w", scanErr)
		}
		raw := dataScan.String
		if raw == "" || !strings.Contains(raw, id) {
			continue
		}
		dataMap := make(map[string]any)
		if unmarshalErr := json.Unmarshal([]byte(raw), &dataMap); unmarshalErr != nil {
			continue
		}
		changed := false
		if top, _ := dataMap["proxyPoolId"].(string); top == id {
			delete(dataMap, "proxyPoolId")
			changed = true
		}
		if psd, ok := dataMap["providerSpecificData"].(map[string]any); ok && psd != nil {
			if p, _ := psd["proxyPoolId"].(string); p == id {
				delete(psd, "proxyPoolId")
				changed = true
			}
		}
		if !changed {
			continue
		}
		encoded, marshalErr := json.Marshal(dataMap)
		if marshalErr != nil {
			_ = rows.Close()
			return 0, fmt.Errorf("marshal connection %s for detach: %w", idScan, marshalErr)
		}
		updates = append(updates, connRow{id: idScan, data: string(encoded)})
	}
	if rowsErr := rows.Err(); rowsErr != nil {
		_ = rows.Close()
		return 0, fmt.Errorf("iterate connections for detach: %w", rowsErr)
	}
	_ = rows.Close()

	now := time.Now().UTC().Format(time.RFC3339)
	for _, u := range updates {
		if _, execErr := tx.Exec(`UPDATE providerConnections SET data = ?, updatedAt = ? WHERE id = ?`, u.data, now, u.id); execErr != nil {
			return 0, fmt.Errorf("detach connection %s: %w", u.id, execErr)
		}
	}
	if err := tx.Commit(); err != nil {
		return 0, fmt.Errorf("commit detach proxy pool: %w", err)
	}

	_ = r.updateSettings(func(existing map[string]any) error {
		if strats, ok := existing["providerStrategies"].(map[string]any); ok && strats != nil {
			for _, entryAny := range strats {
				entry, ok := entryAny.(map[string]any)
				if !ok || entry == nil {
					continue
				}
				if p, _ := entry["proxyPoolId"].(string); p == id {
					delete(entry, "proxyPoolId")
				}
			}
		}
		return nil
	})
	return len(updates), nil
}

// UpdateProxyPool updates a proxy pool's data, isActive, and testStatus.
func (r *Repo) UpdateProxyPool(id string, updates map[string]any) error {
	var dataStr string
	var isActive int
	// testStatus is nullable in the shared schema (see ListProxyPools): a pool
	// that was never probed by this dashboard carries NULL, and scanning it
	// into a plain string failed every update with a 500.
	var testStatus sql.NullString
	err := r.db.QueryRow(`SELECT data, isActive, testStatus FROM proxyPools WHERE id = ?`, id).Scan(&dataStr, &isActive, &testStatus)
	if err != nil {
		return err
	}
	existing := map[string]any{}
	_ = json.Unmarshal([]byte(dataStr), &existing)
	if existing == nil {
		existing = map[string]any{}
	}
	newToken := ""
	clearToken := false
	for k, v := range updates {
		switch k {
		case "isActive":
			if b, ok := v.(bool); ok {
				if b {
					isActive = 1
				} else {
					isActive = 0
				}
			}
		case "testStatus":
			if s, ok := v.(string); ok {
				testStatus = sql.NullString{String: s, Valid: true}
			}
		case "relayToken":
			if s, ok := v.(string); ok && strings.TrimSpace(s) != "" {
				newToken = strings.TrimSpace(s)
			}
		case "clearRelayToken":
			if b, ok := v.(bool); ok && b {
				clearToken = true
			}
		case "hasRelayToken":
			// Derived flag, never accepted from a caller.
		case "providerScope":
			if s, ok := v.(string); ok {
				norm := NormalizePoolProviderScope(s)
				if norm == "" {
					delete(existing, "providerScope")
				} else {
					existing["providerScope"] = norm
				}
			} else if v == nil {
				delete(existing, "providerScope")
			}
		case "priority":
			switch n := v.(type) {
			case float64:
				if int(n) > 0 {
					existing["priority"] = int(n)
				} else {
					delete(existing, "priority")
				}
			case int:
				if n > 0 {
					existing["priority"] = n
				} else {
					delete(existing, "priority")
				}
			case nil:
				delete(existing, "priority")
			}
		default:
			if k != "id" && k != "createdAt" && k != "updatedAt" {
				existing[k] = v
			}
		}
	}
	// GetProxyPool prefers the urls array over proxyUrl. Editing the URL of a
	// pool that came from the shared dashboard with a urls array would write
	// proxyUrl beside the stale array and every request would keep dialling the
	// old address. An explicit urls update in the same payload is kept.
	if s, ok := updates["proxyUrl"].(string); ok && strings.TrimSpace(s) != "" {
		if _, hasURLs := updates["urls"]; !hasURLs {
			delete(existing, "urls")
		}
	}
	wrapped, ciphertext := "", ""
	tokenChanged := newToken != "" || clearToken
	if tokenChanged {
		if err := r.ensureProxyPoolSecretColumns(); err != nil {
			return err
		}
		if newToken != "" {
			var plaintext string
			var err error
			wrapped, ciphertext, plaintext, err = r.sealProxyPoolToken(newToken)
			if err != nil {
				return err
			}
			delete(existing, "relayToken")
			existing["hasRelayToken"] = true
			if plaintext != "" {
				existing["relayToken"] = plaintext
			}
		} else {
			delete(existing, "relayToken")
			delete(existing, "hasRelayToken")
		}
	}
	updatedBytes, _ := json.Marshal(existing)
	now := time.Now().UTC().Format(time.RFC3339)
	if tokenChanged {
		_, err = r.db.Exec(
			`UPDATE proxyPools SET data = ?, isActive = ?, testStatus = ?, updatedAt = ?, relayTokenWrappedDEK = ?, relayTokenCiphertext = ? WHERE id = ?`,
			string(updatedBytes), isActive, testStatus, now, wrapped, ciphertext, id,
		)
	} else {
		_, err = r.db.Exec(`UPDATE proxyPools SET data = ?, isActive = ?, testStatus = ?, updatedAt = ? WHERE id = ?`,
			string(updatedBytes), isActive, testStatus, now, id)
	}
	r.proxyPoolCache.Delete(id)
	r.invalidateActivePoolIDs()
	return err
}

// SetProxyPoolStatus updates only testStatus and lastTestedAt on a pool.
func (r *Repo) SetProxyPoolStatus(id string, status string, latencyMs int64) error {
	var dataStr string
	var isActive int
	// testStatus is nullable in the shared schema (see ListProxyPools).
	var currentStatus sql.NullString
	err := r.db.QueryRow(`SELECT data, isActive, testStatus FROM proxyPools WHERE id = ?`, id).Scan(&dataStr, &isActive, &currentStatus)
	if err != nil {
		return err
	}
	var existing map[string]any
	_ = json.Unmarshal([]byte(dataStr), &existing)
	if existing == nil {
		existing = make(map[string]any)
	}
	now := time.Now().UTC().Format(time.RFC3339)
	existing["lastTestedAt"] = now
	existing["latency"] = latencyMs
	updatedBytes, _ := json.Marshal(existing)
	_, err = r.db.Exec(`UPDATE proxyPools SET data = ?, testStatus = ?, updatedAt = ? WHERE id = ?`,
		string(updatedBytes), status, now, id)
	r.proxyPoolCache.Delete(id)
	return err
}
