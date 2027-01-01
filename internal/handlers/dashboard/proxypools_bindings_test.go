package dashboard

import (
	"bytes"
	json "encoding/json/v2"
	"net/http"
	"net/http/httptest"
	"testing"

	"panrouter/proxy/internal/db"
)

func TestProxyPoolBindings_CountProviderStrategy(t *testing.T) {
	repo, cleanup := setupTestDB(t)
	defer cleanup()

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
		Name: "warp", ProxyURL: "http://172.17.0.1:8001", Type: "http",
	})
	if err != nil {
		t.Fatalf("insert pool: %v", err)
	}
	poolID, _ := pool["id"].(string)

	if err := repo.UpdateSettingsRaw(map[string]any{
		"providerStrategies": map[string]any{
			"opencode": map[string]any{"rotateStrategy": "round-robin"},
		},
	}); err != nil {
		t.Fatalf("seed rotation strategy: %v", err)
	}
	if err := repo.SetProviderStrategy("opencode", db.ProviderStrategy{
		ProxyPoolID: poolID, RotateStrategy: "round-robin",
	}); err != nil {
		t.Fatalf("bind pool to provider: %v", err)
	}

	router := setupTestRouter(repo)
	req := httptest.NewRequest(http.MethodGet, "/api/proxy-pools?includeUsage=true", nil)
	rec := httptest.NewRecorder()
	router.ServeHTTP(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("list pools expected 200, got %d: %s", rec.Code, rec.Body.String())
	}
	var body struct {
		ProxyPools []map[string]any `json:"proxyPools"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &body); err != nil {
		t.Fatalf("decode pools: %v", err)
	}
	if len(body.ProxyPools) != 1 {
		t.Fatalf("want 1 pool, got %d", len(body.ProxyPools))
	}
	if got, _ := body.ProxyPools[0]["boundConnectionCount"].(float64); got != 1 {
		t.Fatalf("boundConnectionCount = %v, want 1 (provider-level binding)", got)
	}

	req = httptest.NewRequest(http.MethodDelete, "/api/proxy-pools/"+poolID, nil)
	rec = httptest.NewRecorder()
	router.ServeHTTP(rec, req)
	if rec.Code != http.StatusConflict {
		t.Fatalf("delete provider-bound pool expected 409, got %d: %s", rec.Code, rec.Body.String())
	}
}

func TestProxyPoolScope_AgnesIsolation(t *testing.T) {
	repo, cleanup := setupTestDB(t)
	defer cleanup()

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
	if err := repo.UpdateSettingsRaw(map[string]any{
		"providerStrategies": map[string]any{
			"opencode": map[string]any{"rotateStrategy": "round-robin"},
		},
	}); err != nil {
		t.Fatalf("seed rotation strategy: %v", err)
	}

	router := setupTestRouter(repo)
	postPool := func(payload map[string]any) string {
		b, _ := json.Marshal(payload)
		rec := httptest.NewRecorder()
		req := httptest.NewRequest(http.MethodPost, "/api/proxy-pools", bytes.NewReader(b))
		req.Header.Set("Content-Type", "application/json")
		router.ServeHTTP(rec, req)
		if rec.Code != http.StatusOK {
			t.Fatalf("POST /api/proxy-pools = %d: %s", rec.Code, rec.Body.String())
		}
		var out map[string]any
		_ = json.Unmarshal(rec.Body.Bytes(), &out)
		id, _ := out["id"].(string)
		return id
	}

	sharedID := postPool(map[string]any{"name": "shared", "proxyUrl": "http://172.17.0.1:8001", "type": "http"})
	agnesID := postPool(map[string]any{"name": "agnes-warp-1", "proxyUrl": "http://100.109.183.101:3101", "type": "http", "providerScope": "agnes-ai"})

	for _, tc := range []struct {
		query string
		want  int
	}{
		{"/api/proxy-pools?includeUsage=true", 2},
		{"/api/proxy-pools?provider=antigravity", 1},
		{"/api/proxy-pools?provider=agnes", 2},
	} {
		rec := httptest.NewRecorder()
		router.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, tc.query, nil))
		var resp struct {
			ProxyPools []map[string]any `json:"proxyPools"`
		}
		_ = json.Unmarshal(rec.Body.Bytes(), &resp)
		if len(resp.ProxyPools) != tc.want {
			t.Fatalf("GET %s returned %d pools, want %d", tc.query, len(resp.ProxyPools), tc.want)
		}
	}

	delAgnes := httptest.NewRecorder()
	router.ServeHTTP(delAgnes, httptest.NewRequest(http.MethodDelete, "/api/proxy-pools/"+agnesID, nil))
	if delAgnes.Code != http.StatusOK {
		t.Fatalf("delete unscoped-by-opencode agnes pool expected 200, got %d: %s", delAgnes.Code, delAgnes.Body.String())
	}

	delShared := httptest.NewRecorder()
	router.ServeHTTP(delShared, httptest.NewRequest(http.MethodDelete, "/api/proxy-pools/"+sharedID, nil))
	if delShared.Code != http.StatusConflict {
		t.Fatalf("delete shared pool expected 409, got %d: %s", delShared.Code, delShared.Body.String())
	}
}

// A create request that carries a urls array (the shared dashboard's shape)
// must keep those URLs; dropping them produced a pool rotation refused to pick.
func TestCreateProxyPool_HonorsURLsArray(t *testing.T) {
	repo, cleanup := setupTestDB(t)
	defer cleanup()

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
	router := setupTestRouter(repo)

	body := `{"name":"multi","urls":["http://100.64.0.1:3101","http://100.64.0.2:3102"],"type":"http"}`
	req := httptest.NewRequest(http.MethodPost, "/api/proxy-pools", bytes.NewReader([]byte(body)))
	req.Header.Set("Content-Type", "application/json")
	rec := httptest.NewRecorder()
	router.ServeHTTP(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("POST /api/proxy-pools = %d: %s", rec.Code, rec.Body.String())
	}
	var out map[string]any
	if err := json.Unmarshal(rec.Body.Bytes(), &out); err != nil {
		t.Fatalf("decode response: %v", err)
	}
	id, _ := out["id"].(string)
	if id == "" {
		t.Fatal("response missing pool id")
	}
	pool, err := repo.GetProxyPool(id)
	if err != nil || pool == nil {
		t.Fatalf("GetProxyPool: pool=%v err=%v", pool, err)
	}
	if len(pool.URLs) != 2 || pool.URLs[0] != "http://100.64.0.1:3101" || pool.URLs[1] != "http://100.64.0.2:3102" {
		t.Errorf("URLs = %v, want both urls", pool.URLs)
	}
}
