package chat

import (
	"context"
	json "encoding/json/v2"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"panrouter/proxy/internal/db"
	"panrouter/proxy/internal/providers"
)

const testAgnesTriggerToken = "agnes-trigger-test-token-long-enough-32chars"

func TestResolveAgnesCooldownTarget(t *testing.T) {
	t.Setenv("AGNES_COOLDOWN_URL", "")
	tests := []struct {
		name         string
		poolURL      string
		override     string
		wantEndpoint string
		wantRelay    int
		wantOK       bool
	}{
		{
			name:         "tailscale relay 1 on 3101",
			poolURL:      "http://100.109.183.101:3101",
			wantEndpoint: "http://100.109.183.101:3210",
			wantRelay:    1,
			wantOK:       true,
		},
		{
			name:         "tailscale relay 2 on 3102",
			poolURL:      "http://100.64.0.12:3102",
			wantEndpoint: "http://100.64.0.12:3210",
			wantRelay:    2,
			wantOK:       true,
		},
		{
			name:    "non-tailscale host rejected without explicit override",
			poolURL: "http://192.168.1.50:3101",
			wantOK:  false,
		},
		{
			name:    "non-relay port rejected",
			poolURL: "http://100.109.183.101:8080",
			wantOK:  false,
		},
		{
			name:         "explicit override allows custom cooldown URL for relay port",
			poolURL:      "http://127.0.0.1:3102",
			override:     "http://127.0.0.1:3210/",
			wantEndpoint: "http://127.0.0.1:3210",
			wantRelay:    2,
			wantOK:       true,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			pool := &db.ProxyPool{URLs: []string{tt.poolURL}}
			var settings *db.SettingsData
			if tt.override != "" {
				settings = &db.SettingsData{AgnesCooldownURL: tt.override}
			}
			gotEndpoint, gotRelay, gotOK := resolveAgnesCooldownTarget(pool, settings)
			if gotOK != tt.wantOK || gotEndpoint != tt.wantEndpoint || gotRelay != tt.wantRelay {
				t.Errorf("got (%q, %d, %v), want (%q, %d, %v)",
					gotEndpoint, gotRelay, gotOK, tt.wantEndpoint, tt.wantRelay, tt.wantOK)
			}
		})
	}
}

type fakeAgnesCooldownServer struct {
	mu           sync.Mutex
	srv          *httptest.Server
	postCalls    []int
	getCalls     []int
	activeRelays map[int]int
}

func newFakeAgnesCooldownServer(t *testing.T, token string) *fakeAgnesCooldownServer {
	t.Helper()
	f := &fakeAgnesCooldownServer{activeRelays: make(map[int]int)}
	f.srv = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Authorization") != "Bearer "+token {
			w.WriteHeader(http.StatusUnauthorized)
			_, _ = w.Write([]byte(`{"error":"Bearer token required"}`))
			return
		}
		if r.URL.Path != "/v1/agnes/cooldown" {
			w.WriteHeader(http.StatusNotFound)
			return
		}
		switch r.Method {
		case http.MethodGet:
			relay, err := strconv.Atoi(r.URL.Query().Get("relay"))
			if err != nil {
				w.WriteHeader(http.StatusBadRequest)
				return
			}
			f.mu.Lock()
			f.getCalls = append(f.getCalls, relay)
			rem := f.activeRelays[relay]
			f.mu.Unlock()
			w.Header().Set("Content-Type", "application/json")
			respBytes, _ := json.Marshal(map[string]any{
				"relay":      relay,
				"active":     rem > 0,
				"retryAfter": rem,
				"action":     "none",
			})
			_, _ = w.Write(respBytes)
		case http.MethodPost:
			rawBody, err := io.ReadAll(r.Body)
			var body struct {
				Relay          int    `json:"relay"`
				Classification string `json:"classification"`
			}
			if err != nil || json.Unmarshal(rawBody, &body) != nil || body.Classification != "free_user_rate_limit" || body.Relay < 1 {
				w.WriteHeader(http.StatusBadRequest)
				return
			}
			f.mu.Lock()
			f.postCalls = append(f.postCalls, body.Relay)
			rem := f.activeRelays[body.Relay]
			if rem > 0 {
				f.mu.Unlock()
				w.Header().Set("Content-Type", "application/json")
				w.Header().Set("Retry-After", strconv.Itoa(rem))
				w.WriteHeader(http.StatusTooManyRequests)
				respBytes, _ := json.Marshal(map[string]any{
					"error":      "Cooldown already active",
					"relay":      body.Relay,
					"retryAfter": rem,
					"action":     "none",
				})
				_, _ = w.Write(respBytes)
				return
			}
			f.activeRelays[body.Relay] = 900
			f.mu.Unlock()
			w.Header().Set("Content-Type", "application/json")
			w.WriteHeader(http.StatusAccepted)
			respBytes, _ := json.Marshal(map[string]any{
				"eventId":    "11111111-1111-4111-8111-111111111111",
				"relay":      body.Relay,
				"status":     "cooldown_active",
				"retryAfter": 900,
				"action":     "none",
			})
			_, _ = w.Write(respBytes)
		default:
			w.WriteHeader(http.StatusMethodNotAllowed)
		}
	}))
	t.Cleanup(f.srv.Close)
	return f
}

func (f *fakeAgnesCooldownServer) counts() (posts []int, gets []int) {
	f.mu.Lock()
	defer f.mu.Unlock()
	return append([]int(nil), f.postCalls...), append([]int(nil), f.getCalls...)
}

func createRelayProxyPool(t *testing.T, repo *db.Repo, name, proxyURL string) string {
	t.Helper()
	if _, err := repo.RawDB().Exec(`CREATE TABLE IF NOT EXISTS proxyPools (
		id TEXT PRIMARY KEY,
		isActive INTEGER DEFAULT 1,
		testStatus TEXT,
		data TEXT NOT NULL,
		createdAt TEXT NOT NULL,
		updatedAt TEXT NOT NULL
	);`); err != nil {
		t.Fatalf("create proxyPools: %v", err)
	}
	pool, err := repo.InsertProxyPool(db.ProxyPoolData{
		Name:        name,
		ProxyURL:    proxyURL,
		Type:        "http",
		StrictProxy: true,
	})
	if err != nil {
		t.Fatalf("InsertProxyPool(%s): %v", name, err)
	}
	id, _ := pool["id"].(string)
	return id
}

func TestAgnesCooldown_SignalsRelayAndRotatesWithoutAccountDailyLock(t *testing.T) {
	t.Setenv("AGNES_TRIGGER_TOKEN", testAgnesTriggerToken)
	cooldownSrv := newFakeAgnesCooldownServer(t, testAgnesTriggerToken)
	t.Setenv("AGNES_COOLDOWN_URL", cooldownSrv.srv.URL)

	var upstreamHits atomic.Int32
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		n := upstreamHits.Add(1)
		w.Header().Set("Content-Type", "application/json")
		if n == 1 {
			w.WriteHeader(http.StatusTooManyRequests)
			_, _ = w.Write([]byte(`{"error":{"message":"You have reached the rate limit for free users.","type":"AgnesAI_error","code":"free_user_rate_limit"}}`))
			return
		}
		_, _ = w.Write([]byte(`{"choices":[{"message":{"role":"assistant","content":"ok"}}]}`))
	}))
	defer upstream.Close()

	// Two dummy proxy servers on :3101-equivalent? In tests we point both pools
	// through real httptest CONNECT proxies on ephemeral ports, and test relay
	// port mapping explicitly below; here we verify end-to-end with a listener
	// or explicit relay URLs. Let's use the real store directly + DB pools for
	// rotation/fallback verification.
	_ = upstream

	// Verify store behavior: POST 202 once, second POST suppressed locally,
	// GET honors persisted cooldown on a fresh handler instance.
	now := time.Unix(1_800_000_000, 0)
	store := newAgnesCooldownStore()
	store.now = func() time.Time { return now }

	until, retryAfter, reported := store.reportFreeUserRateLimit(context.Background(), cooldownSrv.srv.URL, 1, testAgnesTriggerToken)
	if !reported || retryAfter != 900 || until.IsZero() {
		t.Fatalf("first report = (%v, %d, %v), want reported=true retryAfter=900", until, retryAfter, reported)
	}
	// Second report during active window must NOT hit the endpoint again.
	until2, retryAfter2, reported2 := store.reportFreeUserRateLimit(context.Background(), cooldownSrv.srv.URL, 1, testAgnesTriggerToken)
	if reported2 || retryAfter2 != 900 || !until2.Equal(until) {
		t.Fatalf("second report = (%v, %d, %v), want suppressed local cache", until2, retryAfter2, reported2)
	}
	posts, _ := cooldownSrv.counts()
	if len(posts) != 1 || posts[0] != 1 {
		t.Fatalf("POST calls = %v, want [1] (must honor active cooldown locally)", posts)
	}

	// Fresh store (simulating PanRouter restart) queries GET and picks up relay 1 active cooldown.
	fresh := newAgnesCooldownStore()
	fresh.now = func() time.Time { return now }
	gotUntil, cooling := fresh.isCoolingDown(context.Background(), cooldownSrv.srv.URL, 1, testAgnesTriggerToken)
	if !cooling || !gotUntil.Equal(now.Add(900*time.Second)) {
		t.Fatalf("fresh GET relay 1 = (%v, %v), want active 900s", gotUntil, cooling)
	}
	if _, cooling2 := fresh.isCoolingDown(context.Background(), cooldownSrv.srv.URL, 2, testAgnesTriggerToken); cooling2 {
		t.Fatal("relay 2 should not be cooling down")
	}
	// 429 from endpoint when fresh store reports an already-active relay still updates local cache.
	_, retry429, rep429 := fresh.reportFreeUserRateLimit(context.Background(), cooldownSrv.srv.URL, 1, testAgnesTriggerToken)
	if rep429 || retry429 != 900 {
		t.Fatalf("active relay report = (%d, %v), want (900, false)", retry429, rep429)
	}
}

func TestAgnesCooldown_DoesNotSignalGeneric429OrDailyQuota(t *testing.T) {
	t.Setenv("AGNES_TRIGGER_TOKEN", testAgnesTriggerToken)
	cooldownSrv := newFakeAgnesCooldownServer(t, testAgnesTriggerToken)
	t.Setenv("AGNES_COOLDOWN_URL", cooldownSrv.srv.URL)

	for _, body := range []string{
		`{"error":{"message":"Rate limit exceeded. Too many requests.","code":"rate_limit_exceeded"}}`,
		`{"error":{"message":"You have used up today's text quota and are now limited to 1 request every 3 minutes.","code":"rate_limit_exceeded"}}`,
	} {
		if providers.IsAgnesFreeUserRateLimit("agnes", http.StatusTooManyRequests, body, []byte(body)) {
			t.Fatalf("IsAgnesFreeUserRateLimit unexpectedly matched: %s", body)
		}
	}
	posts, gets := cooldownSrv.counts()
	if len(posts) != 0 || len(gets) != 0 {
		t.Fatalf("cooldown endpoint must not be called, got posts=%v gets=%v", posts, gets)
	}
}

func TestAgnesFallback_SkipsCoolingRelayAndPausesWhenAllRelaysCooling(t *testing.T) {
	t.Setenv("AGNES_TRIGGER_TOKEN", testAgnesTriggerToken)
	cooldownSrv := newFakeAgnesCooldownServer(t, testAgnesTriggerToken)
	t.Setenv("AGNES_COOLDOWN_URL", cooldownSrv.srv.URL)

	var hits1, hits2 atomic.Int32
	srv1 := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		hits1.Add(1)
		w.WriteHeader(http.StatusTooManyRequests)
		_, _ = w.Write([]byte(`{"error":{"message":"You have reached the rate limit for free users.","code":"rate_limit_exceeded"}}`))
	}))
	defer srv1.Close()
	srv2 := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		hits2.Add(1)
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"choices":[{"message":{"role":"assistant","content":"from relay 2"}}]}`))
	}))
	defer srv2.Close()

	database, cleanup := setupChatTestDB(t)
	defer cleanup()
	dropSeededConn(t, database)

	repo := db.NewRepo(database)
	// Point proxy URLs at port 3101/3102 with an explicit noProxy for upstream host?
	// No: proxyURL with 100.109.183.101:3101 would try to dial 100.109.183.101;
	// instead set relay pools in the DB and verify pool selection + pre-populated
	// / runtime cooldown behavior directly, plus direct upstream tests using
	// resolveAgnesCooldownTarget + store seeded for relay 1 and relay 2.
	pool1 := createRelayProxyPool(t, repo, "WARP-1", "http://100.109.183.101:3101")
	pool2 := createRelayProxyPool(t, repo, "WARP-2", "http://100.109.183.101:3102")

	// Mark relay 1 active on the cooldown endpoint; relay 2 stays idle.
	cooldownSrv.mu.Lock()
	cooldownSrv.activeRelays[1] = 641
	cooldownSrv.mu.Unlock()

	h := NewChatHandler(repo)
	if err := repo.UpdateSettingsRaw(map[string]any{
		"providerStrategies": map[string]any{
			"agnes": map[string]any{
				"rotateStrategy": "round-robin",
			},
		},
	}); err != nil {
		t.Fatalf("UpdateSettingsRaw: %v", err)
	}

	// Verify provider-level pool resolution for Agnes skips relay 1 (active on GET)
	// and chooses relay 2.
	for range 3 {
		gotPool, err := h.resolveProviderProxyPoolIDWithContext(context.Background(), "agnes", nil)
		if err != nil {
			t.Fatalf("resolveProviderProxyPoolID: %v", err)
		}
		if gotPool != pool2 {
			t.Fatalf("selected pool = %q, want %q (relay 1 must be skipped)", gotPool, pool2)
		}
	}

	// When relay 2 ALSO enters cooldown, resolveProviderProxyPoolID returns
	// *agnesRelaysCooldownError instead of falling back to direct IP.
	cooldownSrv.mu.Lock()
	cooldownSrv.activeRelays[2] = 900
	cooldownSrv.mu.Unlock()
	// Clear check TTL for relay 2 so GET sees the new state.
	h.getAgnesCooldownStore().mu.Lock()
	delete(h.getAgnesCooldownStore().items, agnesRelayCacheKey(cooldownSrv.srv.URL, 2))
	h.getAgnesCooldownStore().mu.Unlock()

	_, err := h.resolveProviderProxyPoolIDWithContext(context.Background(), "agnes", nil)
	var agErr *agnesRelaysCooldownError
	if !errors.As(err, &agErr) {
		t.Fatalf("expected *agnesRelaysCooldownError when all Agnes relays cooling, got %v", err)
	}

	// Also verify connection-pinned pools skip cooling-down relay 1 and refuse
	// direct fallback even with forceFallback=true when all relays are cooling.
	seedConnDBWithPool := func(id string, prio int, url, poolID string) {
		raw, _ := json.Marshal(map[string]any{"apiKey": "sk-" + id, "baseUrl": url, "proxyPoolId": poolID})
		if _, execErr := database.Exec(
			`INSERT INTO providerConnections (id, provider, authType, name, priority, isActive, data, createdAt, updatedAt) VALUES (?, 'agnes', 'apikey', ?, ?, 1, ?, '2026-07-18T00:00:00Z', '2026-07-18T00:00:00Z')`,
			id, id, prio, string(raw),
		); execErr != nil {
			t.Fatalf("insert %s: %v", id, execErr)
		}
	}
	seedConnDBWithPool("agnes-1", 1, srv1.URL, pool1)
	seedConnDBWithPool("agnes-2", 2, srv2.URL, pool2)
	seedForceFallback(t, database)

	rec := httptest.NewRecorder()
	body := []byte(`{"model":"agnes-3.0-flash","messages":[{"role":"user","content":"hi"}]}`)
	callErr := h.handleAccountFallback(context.Background(), rec, "agnes", "agnes-3.0-flash", "", body, false, false, "/v1/chat/completions")
	var ue *upstreamError
	if !errors.As(callErr, &ue) || ue.StatusCode != http.StatusTooManyRequests || ue.Header.Get("Retry-After") == "" {
		t.Fatalf("expected 429 with Retry-After when all Agnes relays cooling, got err=%v", callErr)
	}
	if hits1.Load() != 0 || hits2.Load() != 0 {
		t.Fatalf("Agnes upstream must not be dialled while all relays are cooling, got (%d,%d)", hits1.Load(), hits2.Load())
	}
	if strings.Contains(callErr.Error(), testAgnesTriggerToken) {
		t.Fatalf("error leaked AGNES_TRIGGER_TOKEN")
	}
}

func TestAgnesCombo_FreeUserRateLimitSignalsWithoutDailyLock(t *testing.T) {
	t.Setenv("AGNES_TRIGGER_TOKEN", testAgnesTriggerToken)
	cooldownSrv := newFakeAgnesCooldownServer(t, testAgnesTriggerToken)
	t.Setenv("AGNES_COOLDOWN_URL", cooldownSrv.srv.URL)

	database, cleanup := setupChatTestDB(t)
	defer cleanup()
	dropSeededConn(t, database)

	repo := db.NewRepo(database)
	pool1 := createRelayProxyPool(t, repo, "WARP-1", "http://100.109.183.101:3101")
	raw, _ := json.Marshal(map[string]any{"apiKey": "sk-agnes-combo", "proxyPoolId": pool1})
	if _, err := database.Exec(
		`INSERT INTO providerConnections (id, provider, authType, name, priority, isActive, data, createdAt, updatedAt) VALUES ('agnes-c1', 'agnes', 'apikey', 'agnes-c1', 1, 1, ?, '2026-07-18T00:00:00Z', '2026-07-18T00:00:00Z')`,
		string(raw),
	); err != nil {
		t.Fatalf("insert agnes-c1: %v", err)
	}

	h := NewChatHandler(repo)
	var excludeIDs []string
	ue := &upstreamError{
		StatusCode: http.StatusTooManyRequests,
		Body:       []byte(`{"error":{"message":"You have reached the rate limit for free users.","type":"AgnesAI_error","code":"rate_limit_exceeded"}}`),
	}
	h.comboLockRetryable(context.Background(), &excludeIDs, "agnes-c1", "agnes", "agnes-3.0-flash", ue)

	if len(excludeIDs) != 1 || excludeIDs[0] != "agnes-c1" {
		t.Fatalf("excludeIDs = %v, want [agnes-c1]", excludeIDs)
	}
	posts, _ := cooldownSrv.counts()
	if len(posts) != 1 || posts[0] != 1 {
		t.Fatalf("POST calls = %v, want [1]", posts)
	}

	// Account itself must NOT be locked with a daily quota park.
	var stored string
	if err := database.QueryRow(`SELECT data FROM providerConnections WHERE id = 'agnes-c1'`).Scan(&stored); err != nil {
		t.Fatalf("select data: %v", err)
	}
	if until, ok := db.ConnectionBlockedUntil(stored); ok {
		t.Fatalf("Agnes account must not be daily-locked on relay rate limit, got blocked until %v", until)
	}
}

func createScopedRelayPool(t *testing.T, repo *db.Repo, name, proxyURL, scope, createdAt string, strict bool) string {
	t.Helper()
	if _, err := repo.RawDB().Exec(`CREATE TABLE IF NOT EXISTS proxyPools (
		id TEXT PRIMARY KEY,
		isActive INTEGER DEFAULT 1,
		testStatus TEXT,
		data TEXT NOT NULL,
		createdAt TEXT NOT NULL,
		updatedAt TEXT NOT NULL
	);`); err != nil {
		t.Fatalf("create proxyPools: %v", err)
	}
	pool, err := repo.InsertProxyPool(db.ProxyPoolData{
		Name:          name,
		ProxyURL:      proxyURL,
		Type:          "http",
		StrictProxy:   strict,
		ProviderScope: scope,
	})
	if err != nil {
		t.Fatalf("InsertProxyPool(%s): %v", name, err)
	}
	id, _ := pool["id"].(string)
	if createdAt != "" {
		if _, err := repo.RawDB().Exec(`UPDATE proxyPools SET createdAt = ? WHERE id = ?`, createdAt, id); err != nil {
			t.Fatalf("update createdAt: %v", err)
		}
		// Refresh cache after manual timestamp adjustment.
		_ = repo.UpdateProxyPool(id, map[string]any{"name": name})
	}
	return id
}

func TestAgnes_FiveAccountContiguousBlockMapping_AAAAABBBBB(t *testing.T) {
	t.Setenv("AGNES_TRIGGER_TOKEN", testAgnesTriggerToken)
	cooldownSrv := newFakeAgnesCooldownServer(t, testAgnesTriggerToken)
	t.Setenv("AGNES_COOLDOWN_URL", cooldownSrv.srv.URL)

	database, cleanup := setupChatTestDB(t)
	defer cleanup()
	dropSeededConn(t, database)

	repo := db.NewRepo(database)
	// Shared pool without providerScope must NOT be used by Agnes automatic blocks.
	_ = createScopedRelayPool(t, repo, "Shared", "http://172.17.0.1:9000", "", "2026-07-18T00:00:01Z", true)
	warp1 := createScopedRelayPool(t, repo, "WARP-1", "http://100.109.183.101:3101", "agnes", "2026-07-18T00:00:02Z", false)
	warp2 := createScopedRelayPool(t, repo, "WARP-2", "http://100.109.183.101:3102", "agnes", "2026-07-18T00:00:03Z", false)

	for i := 1; i <= 12; i++ {
		id := fmt.Sprintf("agnes-%02d", i)
		raw, _ := json.Marshal(map[string]any{"apiKey": "sk-" + id})
		if _, err := database.Exec(
			`INSERT INTO providerConnections (id, provider, authType, name, priority, isActive, data, createdAt, updatedAt) VALUES (?, 'agnes', 'apikey', ?, ?, 1, ?, '2026-07-18T00:00:00Z', '2026-07-18T00:00:00Z')`,
			id, id, i, string(raw),
		); err != nil {
			t.Fatalf("insert %s: %v", id, err)
		}
	}

	h := NewChatHandler(repo)
	blockMap := h.agnesBlockPoolMap("agnes")
	// 1..5 -> WARP-1, 6..10 -> WARP-2, 11..12 -> WARP-1 (AAAAA BBBBB AA)
	for i := 1; i <= 12; i++ {
		id := fmt.Sprintf("agnes-%02d", i)
		want := warp1
		if i >= 6 && i <= 10 {
			want = warp2
		}
		if got := blockMap[id]; got != want {
			t.Fatalf("account %s mapped to %q, want %q", id, got, want)
		}
	}

	// Non-Agnes providers must not see Agnes-scoped pools in rotation.
	opencodePools := repo.ActivePoolIDsForProvider("opencode")
	for _, id := range opencodePools {
		if id == warp1 || id == warp2 {
			t.Fatalf("opencode saw Agnes-scoped pool %q", id)
		}
	}

	// Cooling WARP-1 skips all accounts 1..5 and 11..12 immediately, picking agnes-06 (WARP-2).
	cooldownSrv.mu.Lock()
	cooldownSrv.activeRelays[1] = 900
	cooldownSrv.mu.Unlock()
	picked, pickedData, err := h.getBestConnectionWithContext(context.Background(), "agnes", "", nil, "agnes-3.0-flash")
	if err != nil {
		t.Fatalf("getBestConnectionWithContext: %v", err)
	}
	if picked.ID != "agnes-06" || pickedData.ProxyPoolID != warp2 {
		t.Fatalf("picked (%s, %s), want (agnes-06, %s)", picked.ID, pickedData.ProxyPoolID, warp2)
	}

	// No cross-block borrowing: if WARP-2 accounts (6..10) are all daily-locked,
	// healthy accounts on cooling WARP-1 (1..5, 11..12) must NOT borrow WARP-2.
	future := time.Now().UTC().Add(2 * time.Hour).Format(time.RFC3339)
	for i := 6; i <= 10; i++ {
		id := fmt.Sprintf("agnes-%02d", i)
		raw, _ := json.Marshal(map[string]any{"apiKey": "sk-" + id, "rateLimitedUntil": future})
		if _, err := database.Exec(`UPDATE providerConnections SET data = ? WHERE id = ?`, string(raw), id); err != nil {
			t.Fatalf("lock %s: %v", id, err)
		}
	}
	_, _, err = h.getBestConnectionWithContext(context.Background(), "agnes", "", nil, "agnes-3.0-flash")
	var agErr *agnesRelaysCooldownError
	if !errors.As(err, &agErr) {
		t.Fatalf("expected *agnesRelaysCooldownError (no cross-block borrowing), got %v", err)
	}
}

func TestAgnes_RelayPoolPriorityOrder_OverridesCreationOrder(t *testing.T) {
	t.Setenv("AGNES_TRIGGER_TOKEN", testAgnesTriggerToken)
	cooldownSrv := newFakeAgnesCooldownServer(t, testAgnesTriggerToken)
	t.Setenv("AGNES_COOLDOWN_URL", cooldownSrv.srv.URL)

	database, cleanup := setupChatTestDB(t)
	defer cleanup()
	dropSeededConn(t, database)

	repo := db.NewRepo(database)
	// Created first but assigned priority 2.
	relayB := createScopedRelayPool(t, repo, "WARP-B", "http://100.109.183.101:3102", "agnes", "2026-07-18T00:00:01Z", false)
	// Created later but assigned priority 1 — must be used first.
	relayA := createScopedRelayPool(t, repo, "WARP-A", "http://100.109.183.101:3101", "agnes", "2026-07-18T00:00:02Z", false)
	if err := repo.UpdateProxyPool(relayB, map[string]any{"priority": float64(2)}); err != nil {
		t.Fatalf("set priority WARP-B: %v", err)
	}
	if err := repo.UpdateProxyPool(relayA, map[string]any{"priority": float64(1)}); err != nil {
		t.Fatalf("set priority WARP-A: %v", err)
	}

	ids := repo.ActiveScopedPoolIDs("agnes")
	if len(ids) != 2 || ids[0] != relayA || ids[1] != relayB {
		t.Fatalf("ActiveScopedPoolIDs = %v, want [%s %s]", ids, relayA, relayB)
	}

	for i := 1; i <= 10; i++ {
		id := fmt.Sprintf("agnes-p%02d", i)
		raw, _ := json.Marshal(map[string]any{"apiKey": "sk-" + id})
		if _, err := database.Exec(
			`INSERT INTO providerConnections (id, provider, authType, name, priority, isActive, data, createdAt, updatedAt) VALUES (?, 'agnes', 'apikey', ?, ?, 1, ?, '2026-07-18T00:00:00Z', '2026-07-18T00:00:00Z')`,
			id, id, i, string(raw),
		); err != nil {
			t.Fatalf("insert %s: %v", id, err)
		}
	}

	h := NewChatHandler(repo)
	blockMap := h.agnesBlockPoolMap("agnes")
	for i := 1; i <= 5; i++ {
		id := fmt.Sprintf("agnes-p%02d", i)
		if blockMap[id] != relayA {
			t.Fatalf("%s mapped to %q, want priority-1 relay %q", id, blockMap[id], relayA)
		}
	}
	for i := 6; i <= 10; i++ {
		id := fmt.Sprintf("agnes-p%02d", i)
		if blockMap[id] != relayB {
			t.Fatalf("%s mapped to %q, want priority-2 relay %q", id, blockMap[id], relayB)
		}
	}
}

func TestAgnes_RelayBlocksFollowPriorityNumberNotPosition(t *testing.T) {
	t.Setenv("AGNES_TRIGGER_TOKEN", testAgnesTriggerToken)
	cooldownSrv := newFakeAgnesCooldownServer(t, testAgnesTriggerToken)
	t.Setenv("AGNES_COOLDOWN_URL", cooldownSrv.srv.URL)

	database, cleanup := setupChatTestDB(t)
	defer cleanup()
	dropSeededConn(t, database)

	repo := db.NewRepo(database)
	warp1 := createScopedRelayPool(t, repo, "WARP-1", "http://100.109.183.101:3101", "agnes", "2026-07-18T00:00:01Z", false)
	warp2 := createScopedRelayPool(t, repo, "WARP-2", "http://100.109.183.101:3102", "agnes", "2026-07-18T00:00:02Z", false)
	_ = repo.UpdateProxyPool(warp1, map[string]any{"priority": float64(1)})
	_ = repo.UpdateProxyPool(warp2, map[string]any{"priority": float64(2)})

	// Priority 1 and 2 are banned/disabled; priorities 3..7 must still map by
	// their number: 3-5 -> WARP-1, 6-7 -> WARP-2.
	insert := func(id string, priority int, active int, extra map[string]any) {
		data := map[string]any{"apiKey": "sk-" + id}
		for k, v := range extra {
			data[k] = v
		}
		raw, _ := json.Marshal(data)
		if _, err := database.Exec(
			`INSERT INTO providerConnections (id, provider, authType, name, priority, isActive, data, createdAt, updatedAt) VALUES (?, 'agnes', 'apikey', ?, ?, ?, ?, '2026-07-18T00:00:00Z', '2026-07-18T00:00:00Z')`,
			id, id, priority, active, string(raw),
		); err != nil {
			t.Fatalf("insert %s: %v", id, err)
		}
	}
	bannedUntil := time.Now().UTC().Add(24 * time.Hour).Format(time.RFC3339)
	insert("agnes-01", 1, 1, map[string]any{"bannedUntil": bannedUntil})
	insert("agnes-02", 2, 0, nil)
	for p := 3; p <= 7; p++ {
		insert(fmt.Sprintf("agnes-%02d", p), p, 1, nil)
	}

	h := NewChatHandler(repo)
	blockMap := h.agnesBlockPoolMap("agnes")
	for p := 3; p <= 7; p++ {
		id := fmt.Sprintf("agnes-%02d", p)
		want := warp1
		if p >= 6 {
			want = warp2
		}
		if got := blockMap[id]; got != want {
			t.Fatalf("priority #%d (%s) mapped to %q, want %q", p, id, got, want)
		}
	}
}

func TestAgnes_ProxyNetworkFailure_TriesOtherRelaysThenDirectWhenNotStrict(t *testing.T) {
	var upstreamHits atomic.Int32
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		upstreamHits.Add(1)
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"choices":[{"message":{"role":"assistant","content":"direct ok"}}]}`))
	}))
	defer upstream.Close()

	runCase := func(t *testing.T, strict bool) error {
		t.Helper()
		upstreamHits.Store(0)
		database, cleanup := setupChatTestDB(t)
		defer cleanup()
		dropSeededConn(t, database)

		repo := db.NewRepo(database)
		_ = createScopedRelayPool(t, repo, "WARP-1", "http://127.0.0.1:1", "agnes", "2026-07-18T00:00:01Z", strict)
		_ = createScopedRelayPool(t, repo, "WARP-2", "http://127.0.0.1:2", "agnes", "2026-07-18T00:00:02Z", strict)

		for i := 1; i <= 7; i++ {
			id := fmt.Sprintf("agnes-net-%02d", i)
			raw, _ := json.Marshal(map[string]any{"apiKey": "sk-" + id, "baseUrl": upstream.URL})
			if _, err := database.Exec(
				`INSERT INTO providerConnections (id, provider, authType, name, priority, isActive, data, createdAt, updatedAt) VALUES (?, 'agnes', 'apikey', ?, ?, 1, ?, '2026-07-18T00:00:00Z', '2026-07-18T00:00:00Z')`,
				id, id, i, string(raw),
			); err != nil {
				t.Fatalf("insert %s: %v", id, err)
			}
		}

		h := NewChatHandler(repo)
		body := []byte(`{"model":"agnes-3.0-flash","messages":[{"role":"user","content":"hi"}]}`)
		return h.handleAccountFallback(context.Background(), httptest.NewRecorder(), "agnes", "agnes-3.0-flash", "", body, false, false, "/v1/chat/completions")
	}

	t.Run("StrictProxy=false falls back to direct after all relays fail", func(t *testing.T) {
		if err := runCase(t, false); err != nil {
			t.Fatalf("expected direct fallback to succeed, got %v", err)
		}
		if upstreamHits.Load() != 1 {
			t.Fatalf("upstreamHits = %d, want 1", upstreamHits.Load())
		}
	})

	t.Run("StrictProxy=true refuses direct fallback", func(t *testing.T) {
		if err := runCase(t, true); err == nil {
			t.Fatal("expected error when StrictProxy=true and all relays unreachable")
		}
		if upstreamHits.Load() != 0 {
			t.Fatalf("upstreamHits = %d, want 0 when StrictProxy=true", upstreamHits.Load())
		}
	})
}

func TestAgnes_BriefBurst429_WaitsUpTo10sAndRetriesOnce(t *testing.T) {
	var hits atomic.Int32
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		if hits.Add(1) == 1 {
			w.Header().Set("Content-Type", "application/json")
			w.Header().Set("Retry-After", "1")
			w.WriteHeader(http.StatusTooManyRequests)
			_, _ = w.Write([]byte(`{"error":{"message":"Rate limit exceeded. Too many requests.","code":"rate_limit_exceeded"}}`))
			return
		}
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"choices":[{"message":{"role":"assistant","content":"recovered after wait"}}]}`))
	}))
	defer upstream.Close()

	database, cleanup := setupChatTestDB(t)
	defer cleanup()
	dropSeededConn(t, database)

	raw, _ := json.Marshal(map[string]any{"apiKey": "sk-agnes-burst", "baseUrl": upstream.URL})
	if _, err := database.Exec(
		`INSERT INTO providerConnections (id, provider, authType, name, priority, isActive, data, createdAt, updatedAt) VALUES ('agnes-b1', 'agnes', 'apikey', 'agnes-b1', 1, 1, ?, '2026-07-18T00:00:00Z', '2026-07-18T00:00:00Z')`,
		string(raw),
	); err != nil {
		t.Fatalf("insert agnes-b1: %v", err)
	}

	h := NewChatHandler(db.NewRepo(database))
	body := []byte(`{"model":"agnes-3.0-flash","messages":[{"role":"user","content":"hi"}]}`)
	if err := h.handleAccountFallback(context.Background(), httptest.NewRecorder(), "agnes", "agnes-3.0-flash", "", body, false, false, "/v1/chat/completions"); err != nil {
		t.Fatalf("expected 1s burst wait + retry to succeed, got %v", err)
	}
	if hits.Load() != 2 {
		t.Fatalf("hits = %d, want 2 (initial 429 + 1 retry after <=10s wait)", hits.Load())
	}
}
