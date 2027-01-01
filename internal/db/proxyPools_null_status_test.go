package db

import (
	"database/sql"
	"testing"
)

// A pool row whose testStatus is NULL (written by the shared DB / never
// probed) must still be updatable. Scanning testStatus into a plain string
// failed every PUT /api/proxy-pools/{id} with a 500.
func TestUpdateProxyPool_NullTestStatusStillUpdates(t *testing.T) {
	database, cleanup := setupTestDB(t)
	defer cleanup()

	if _, err := database.Exec(`CREATE TABLE proxyPools (
		id TEXT PRIMARY KEY,
		isActive INTEGER DEFAULT 1,
		testStatus TEXT,
		data TEXT NOT NULL,
		createdAt TEXT NOT NULL,
		updatedAt TEXT NOT NULL
	);`); err != nil {
		t.Fatalf("create proxyPools: %v", err)
	}
	if _, err := database.Exec(
		`INSERT INTO proxyPools (id, isActive, testStatus, data, createdAt, updatedAt)
		 VALUES ('pool-null', 1, NULL, '{"name":"old","proxyUrl":"http://100.64.0.1:3101","type":"http"}', '2026-01-01T00:00:00Z', '2026-01-01T00:00:00Z')`,
	); err != nil {
		t.Fatalf("seed proxy pool: %v", err)
	}

	repo := NewRepo(database)
	if err := repo.UpdateProxyPool("pool-null", map[string]any{
		"name":          "WARP-1",
		"priority":      float64(1),
		"providerScope": "agnes",
	}); err != nil {
		t.Fatalf("UpdateProxyPool on NULL testStatus failed: %v", err)
	}

	pool, err := repo.GetProxyPool("pool-null")
	if err != nil {
		t.Fatalf("GetProxyPool: %v", err)
	}
	if pool.Name != "WARP-1" {
		t.Errorf("name = %q, want WARP-1", pool.Name)
	}
	if pool.Priority != 1 {
		t.Errorf("priority = %d, want 1", pool.Priority)
	}
	if pool.ProviderScope != "agnes" {
		t.Errorf("providerScope = %q, want agnes", pool.ProviderScope)
	}

	var testStatus sql.NullString
	if err := database.QueryRow(`SELECT testStatus FROM proxyPools WHERE id = 'pool-null'`).Scan(&testStatus); err != nil {
		t.Fatalf("read back testStatus: %v", err)
	}
	if testStatus.Valid {
		t.Errorf("testStatus = %q, want NULL preserved when not updated", testStatus.String)
	}

	if err := repo.SetProxyPoolStatus("pool-null", "active", 12); err != nil {
		t.Fatalf("SetProxyPoolStatus on NULL testStatus failed: %v", err)
	}
	if err := database.QueryRow(`SELECT testStatus FROM proxyPools WHERE id = 'pool-null'`).Scan(&testStatus); err != nil {
		t.Fatalf("read back testStatus: %v", err)
	}
	if !testStatus.Valid || testStatus.String != "active" {
		t.Errorf("testStatus = %+v, want active", testStatus)
	}
}

// GetProxyPool's cache belongs to one Repo: two databases that happen to use
// the same pool id must never serve each other's row.
func TestGetProxyPool_CacheIsPerRepo(t *testing.T) {
	seed := func(name string) *Repo {
		database, cleanup := setupTestDB(t)
		t.Cleanup(cleanup)
		if _, err := database.Exec(`CREATE TABLE proxyPools (
			id TEXT PRIMARY KEY,
			isActive INTEGER DEFAULT 1,
			testStatus TEXT,
			data TEXT NOT NULL,
			createdAt TEXT NOT NULL,
			updatedAt TEXT NOT NULL
		);`); err != nil {
			t.Fatalf("create proxyPools: %v", err)
		}
		if _, err := database.Exec(
			`INSERT INTO proxyPools (id, isActive, testStatus, data, createdAt, updatedAt)
			 VALUES ('pool-shared', 1, 'active', ?, '2026-01-01T00:00:00Z', '2026-01-01T00:00:00Z')`,
			`{"name":"`+name+`","proxyUrl":"http://100.64.0.1:3101","type":"http"}`,
		); err != nil {
			t.Fatalf("seed pool: %v", err)
		}
		return NewRepo(database)
	}

	repoA := seed("A")
	repoB := seed("B")

	gotA, err := repoA.GetProxyPool("pool-shared")
	if err != nil || gotA == nil {
		t.Fatalf("repoA.GetProxyPool: pool=%v err=%v", gotA, err)
	}
	gotB, err := repoB.GetProxyPool("pool-shared")
	if err != nil || gotB == nil {
		t.Fatalf("repoB.GetProxyPool: pool=%v err=%v", gotB, err)
	}
	if gotA.Name != "A" {
		t.Errorf("repoA pool name = %q, want A", gotA.Name)
	}
	if gotB.Name != "B" {
		t.Errorf("repoB pool name = %q, want B (another Repo's cached pool leaked)", gotB.Name)
	}
}

// GetProxyPool prefers the urls array over proxyUrl. Editing proxyUrl on a pool
// that carries a stale urls array must replace the array, or the edit is
// silently ignored and every request keeps dialling the old address.
func TestUpdateProxyPool_ReplacesStaleURLsArray(t *testing.T) {
	database, cleanup := setupTestDB(t)
	defer cleanup()

	if _, err := database.Exec(`CREATE TABLE proxyPools (
		id TEXT PRIMARY KEY,
		isActive INTEGER DEFAULT 1,
		testStatus TEXT,
		data TEXT NOT NULL,
		createdAt TEXT NOT NULL,
		updatedAt TEXT NOT NULL
	);`); err != nil {
		t.Fatalf("create proxyPools: %v", err)
	}
	if _, err := database.Exec(
		`INSERT INTO proxyPools (id, isActive, testStatus, data, createdAt, updatedAt)
		 VALUES ('pool-urls', 1, 'active', '{"name":"warp","urls":["http://100.64.0.1:3101"],"type":"http"}', '2026-01-01T00:00:00Z', '2026-01-01T00:00:00Z')`,
	); err != nil {
		t.Fatalf("seed pool: %v", err)
	}
	repo := NewRepo(database)

	if err := repo.UpdateProxyPool("pool-urls", map[string]any{
		"proxyUrl": "http://100.64.0.2:3102",
	}); err != nil {
		t.Fatalf("UpdateProxyPool: %v", err)
	}
	pool, err := repo.GetProxyPool("pool-urls")
	if err != nil || pool == nil {
		t.Fatalf("GetProxyPool: pool=%v err=%v", pool, err)
	}
	if len(pool.URLs) != 1 || pool.URLs[0] != "http://100.64.0.2:3102" {
		t.Errorf("URLs = %v, want the updated proxyUrl only", pool.URLs)
	}
}
