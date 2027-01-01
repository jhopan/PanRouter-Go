package dashboard

import (
	json "encoding/json/v2"
	"net/http"
	"net/http/httptest"
	"testing"
)

// An unpinned Agnes connection must name the WARP relay its 5-account block
// lands on, so the dashboard row shows the pool even though nothing is pinned.
func TestGetConnections_AgnesAutoProxyPoolNames(t *testing.T) {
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
	for _, seed := range []struct {
		id, data, createdAt string
	}{
		{"pool-warp-1", `{"name":"Warp Agnes 1","proxyUrl":"http://100.70.123.73:3101","type":"http","providerScope":"agnes","priority":1}`, "2026-01-01T00:00:00Z"},
		{"pool-warp-2", `{"name":"Warp Agnes 2","proxyUrl":"http://100.70.123.73:3102","type":"http","providerScope":"agnes","priority":2}`, "2026-01-02T00:00:00Z"},
	} {
		if _, err := repo.RawDB().Exec(
			`INSERT INTO proxyPools (id, isActive, testStatus, data, createdAt, updatedAt) VALUES (?, 1, 'passed', ?, ?, ?)`,
			seed.id, seed.data, seed.createdAt, seed.createdAt,
		); err != nil {
			t.Fatalf("seed pool %s: %v", seed.id, err)
		}
	}

	create := func(id string, priority int, data string) {
		t.Helper()
		if err := repo.CreateProviderConnectionFull(id, "agnes", "apikey", id, &priority, data); err != nil {
			t.Fatalf("create connection %s: %v", id, err)
		}
	}
	for i := 1; i <= 6; i++ {
		create("ag-"+string(rune('0'+i)), i, `{"apiKey":"sk-test"}`)
	}
	create("ag-pinned", 7, `{"apiKey":"sk-test","proxyPoolId":"pool-warp-1"}`)
	if err := repo.CreateProviderConnectionFull("oa-1", "openai", "apikey", "oa-1", nil, `{"apiKey":"sk-oa"}`); err != nil {
		t.Fatalf("create openai connection: %v", err)
	}

	router := setupTestRouter(repo)
	rec := httptest.NewRecorder()
	router.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/api/connections", nil))
	if rec.Code != http.StatusOK {
		t.Fatalf("GET /api/connections = %d: %s", rec.Code, rec.Body.String())
	}
	var rows []map[string]any
	if err := json.Unmarshal(rec.Body.Bytes(), &rows); err != nil {
		t.Fatalf("decode connections: %v", err)
	}
	byID := make(map[string]map[string]any, len(rows))
	for _, r := range rows {
		id, _ := r["id"].(string)
		byID[id] = r
	}

	want := map[string]string{
		"ag-1": "Warp Agnes 1",
		"ag-5": "Warp Agnes 1",
		"ag-6": "Warp Agnes 2",
	}
	for id, poolName := range want {
		row := byID[id]
		if row == nil {
			t.Fatalf("connection %s missing from response", id)
		}
		if got, _ := row["autoProxyPoolName"].(string); got != poolName {
			t.Errorf("%s autoProxyPoolName = %q, want %q", id, got, poolName)
		}
		if got, _ := row["autoProxyPoolId"].(string); got == "" {
			t.Errorf("%s autoProxyPoolId is empty", id)
		}
	}

	if row := byID["ag-pinned"]; row["autoProxyPoolId"] != nil {
		t.Errorf("pinned connection must not carry an auto pool, got %v", row["autoProxyPoolId"])
	}
	if row := byID["oa-1"]; row["autoProxyPoolId"] != nil {
		t.Errorf("non-Agnes connection must not carry an auto pool, got %v", row["autoProxyPoolId"])
	}
}
