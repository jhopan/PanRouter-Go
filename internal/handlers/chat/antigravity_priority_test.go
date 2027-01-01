package chat

import (
	"context"
	json "encoding/json/v2"
	"net/http"
	"net/http/httptest"
	"sync/atomic"
	"testing"
	"time"

	"panrouter/proxy/internal/db"
	"panrouter/proxy/internal/handlerutil"
)

// TestHandleAccountFallback_AntigravityFillFirstRespectsPriorityAndSkipsBanned
// verifies the default fill-first fallback mode for Gemini/Antigravity:
// banned, verification-gated, and cooled-down accounts (1-3) are skipped,
// healthy accounts (4-5) are tried strictly in priority order, and failover
// after 429 advances from priority 4 to priority 5.
func TestHandleAccountFallback_AntigravityFillFirstRespectsPriorityAndSkipsBanned(t *testing.T) {
	var hits1, hits2, hits3, hits4, hits5 atomic.Int32
	mkServer := func(counter *atomic.Int32, status int, body string) *httptest.Server {
		return httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
			counter.Add(1)
			w.Header().Set("Content-Type", "application/json")
			w.WriteHeader(status)
			_, _ = w.Write([]byte(body))
		}))
	}

	okJSON := `{"response":{"candidates":[{"content":{"role":"model","parts":[{"text":"ok"}]}}]}}`
	srv1 := mkServer(&hits1, http.StatusForbidden, `{"error":{"message":"This service has been disabled in this account for violation"}}`)
	defer srv1.Close()
	srv2 := mkServer(&hits2, http.StatusForbidden, `{"error":{"message":"Account suspended by Google"}}`)
	defer srv2.Close()
	srv3 := mkServer(&hits3, http.StatusTooManyRequests, `{"error":{"message":"quota exhausted"}}`)
	defer srv3.Close()
	srv4 := mkServer(&hits4, http.StatusTooManyRequests, `{"error":{"message":"Individual quota reached. Resets in 5h.","status":"RESOURCE_EXHAUSTED"}}`)
	defer srv4.Close()
	srv5 := mkServer(&hits5, http.StatusOK, okJSON)
	defer srv5.Close()

	database, cleanup := setupChatTestDB(t)
	defer cleanup()
	dropSeededConn(t, database)

	future := time.Now().UTC().Add(10 * 24 * time.Hour).Format(time.RFC3339)
	shortFuture := time.Now().UTC().Add(30 * time.Minute).Format(time.RFC3339)
	insertAG := func(id string, prio int, fields map[string]any) {
		raw, err := json.Marshal(fields)
		if err != nil {
			t.Fatalf("marshal %s: %v", id, err)
		}
		if _, err := database.Exec(
			`INSERT INTO providerConnections (id, provider, authType, name, priority, isActive, data, createdAt, updatedAt) VALUES (?, 'antigravity', 'oauth', ?, ?, 1, ?, '2026-07-18T00:00:00Z', '2026-07-18T00:00:00Z')`,
			id, id, prio, string(raw),
		); err != nil {
			t.Fatalf("insert %s: %v", id, err)
		}
	}

	insertAG("ag-p1-banned", 1, map[string]any{
		"apiKey": "t1", "accessToken": "t1", "baseUrl": srv1.URL, "projectId": "p1",
		"bannedUntil": future, "banReason": "tos",
	})
	insertAG("ag-p2-legacy-ban", 2, map[string]any{
		"apiKey": "t2", "accessToken": "t2", "baseUrl": srv2.URL, "projectId": "p2",
		"testStatus": "unavailable",
		"lastError":  map[string]any{"status": 403, "message": "Account suspended by Google"},
	})
	insertAG("ag-p3-cooldown", 3, map[string]any{
		"apiKey": "t3", "accessToken": "t3", "baseUrl": srv3.URL, "projectId": "p3",
		"rateLimitedUntil": shortFuture,
	})
	insertAG("ag-p4-first-healthy", 4, map[string]any{
		"apiKey": "t4", "accessToken": "t4", "baseUrl": srv4.URL, "projectId": "p4",
	})
	insertAG("ag-p5-second-healthy", 5, map[string]any{
		"apiKey": "t5", "accessToken": "t5", "baseUrl": srv5.URL, "projectId": "p5",
	})

	repo := db.NewRepo(database)
	seedForceFallback(t, database)
	// Default global fallbackStrategy is fill-first; leave provider strategy unset.
	h := NewChatHandler(repo)
	body := []byte(`{"model":"gemini-3.8-flash-high","messages":[{"role":"user","content":"hi"}]}`)

	for range 2 {
		rec := httptest.NewRecorder()
		if err := h.handleAccountFallback(context.Background(), rec, "antigravity", "gemini-3.8-flash-high", "", body, false, false, "/v1/chat/completions"); err != nil {
			t.Fatalf("handleAccountFallback: %v", err)
		}
	}

	if hits1.Load() != 0 || hits2.Load() != 0 || hits3.Load() != 0 {
		t.Fatalf("skipped accounts 1-3 were dialled (%d,%d,%d), want all 0", hits1.Load(), hits2.Load(), hits3.Load())
	}
	// Request 1 tried p4 (got 429, locked), failed over to p5.
	// Request 2 skipped p4 (locked) and went straight to p5.
	if hits4.Load() != 1 || hits5.Load() != 2 {
		t.Fatalf("hits4=%d hits5=%d, want (1, 2)", hits4.Load(), hits5.Load())
	}
}

// TestHandleAccountFallback_AntigravityTOSBanParksAccount pins that an
// Antigravity 403 ToS ban writes bannedUntil and keeps the account out of
// rotation even when forceFallback=true.
func TestHandleAccountFallback_AntigravityTOSBanParksAccount(t *testing.T) {
	var hits1, hits2 atomic.Int32
	srv1 := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		hits1.Add(1)
		w.WriteHeader(http.StatusForbidden)
		_, _ = w.Write([]byte(`{"error":{"code":403,"message":"This service has been disabled in this account for violation of Terms of Service.","status":"PERMISSION_DENIED"}}`))
	}))
	defer srv1.Close()
	srv2 := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		hits2.Add(1)
		w.WriteHeader(http.StatusOK)
		_, _ = w.Write([]byte(`{"response":{"candidates":[{"content":{"role":"model","parts":[{"text":"ok"}]}}]}}`))
	}))
	defer srv2.Close()

	database, cleanup := setupChatTestDB(t)
	defer cleanup()
	dropSeededConn(t, database)

	insertAG := func(id string, prio int, url string) {
		raw, _ := json.Marshal(map[string]any{
			"apiKey": "tok", "accessToken": "tok", "baseUrl": url, "projectId": id,
		})
		if _, err := database.Exec(
			`INSERT INTO providerConnections (id, provider, authType, name, priority, isActive, data, createdAt, updatedAt) VALUES (?, 'antigravity', 'oauth', ?, ?, 1, ?, '2026-07-18T00:00:00Z', '2026-07-18T00:00:00Z')`,
			id, id, prio, string(raw),
		); err != nil {
			t.Fatalf("insert %s: %v", id, err)
		}
	}
	insertAG("ag-tos-1", 1, srv1.URL)
	insertAG("ag-ok-2", 2, srv2.URL)

	seedForceFallback(t, database)
	h := NewChatHandler(db.NewRepo(database))
	body := []byte(`{"model":"gemini-3.8-flash-high","messages":[{"role":"user","content":"hi"}]}`)

	if err := h.handleAccountFallback(context.Background(), httptest.NewRecorder(), "antigravity", "gemini-3.8-flash-high", "", body, false, false, "/v1/chat/completions"); err != nil {
		t.Fatalf("first call failed: %v", err)
	}
	if err := h.handleAccountFallback(handlerutil.WithProbeContext(context.Background()), httptest.NewRecorder(), "antigravity", "gemini-3.8-flash-high", "", body, false, false, "/v1/chat/completions"); err != nil {
		t.Fatalf("second call (probe) failed: %v", err)
	}
	if hits1.Load() != 1 || hits2.Load() != 2 {
		t.Fatalf("hits = (%d, %d), want (1, 2)", hits1.Load(), hits2.Load())
	}

	var raw string
	if err := database.QueryRow(`SELECT data FROM providerConnections WHERE id = 'ag-tos-1'`).Scan(&raw); err != nil {
		t.Fatalf("read ag-tos-1 data: %v", err)
	}
	if _, _, banned := db.ConnectionBannedUntil(raw); !banned {
		t.Errorf("expected bannedUntil to be recorded on ag-tos-1, got %s", raw)
	}
}

// TestHandleAccountFallback_RoundRobinDoesNotDoubleAdvanceOnCooldown verifies
// that cooled-down priority-1 connections do not advance round-robin stamps
// before healthy priority-2/3 connections rotate.
func TestHandleAccountFallback_RoundRobinDoesNotDoubleAdvanceOnCooldown(t *testing.T) {
	var hits1, hits2, hits3 atomic.Int32
	mkOK := func(c *atomic.Int32) *httptest.Server {
		return httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
			c.Add(1)
			w.Header().Set("Content-Type", "application/json")
			_, _ = w.Write([]byte(`{"choices":[{"message":{"role":"assistant","content":"ok"}}]}`))
		}))
	}
	srv1 := mkOK(&hits1)
	defer srv1.Close()
	srv2 := mkOK(&hits2)
	defer srv2.Close()
	srv3 := mkOK(&hits3)
	defer srv3.Close()

	database, cleanup := setupChatTestDB(t)
	defer cleanup()
	dropSeededConn(t, database)

	future := time.Now().UTC().Add(30 * time.Minute).Format(time.RFC3339)
	insertConn := func(id string, prio int, url string, extra map[string]any) {
		m := map[string]any{"apiKey": "sk-" + id, "baseUrl": url}
		for k, v := range extra {
			m[k] = v
		}
		raw, _ := json.Marshal(m)
		if _, err := database.Exec(
			`INSERT INTO providerConnections (id, provider, authType, name, priority, isActive, data, createdAt, updatedAt) VALUES (?, 'gemini', 'apikey', ?, ?, 1, ?, '2026-07-18T00:00:00Z', '2026-07-18T00:00:00Z')`,
			id, id, prio, string(raw),
		); err != nil {
			t.Fatalf("insert %s: %v", id, err)
		}
	}
	insertConn("g-1-cool", 1, srv1.URL, map[string]any{"rateLimitedUntil": future})
	insertConn("g-2-ok", 2, srv2.URL, nil)
	insertConn("g-3-ok", 3, srv3.URL, nil)

	repo := db.NewRepo(database)
	if err := repo.SetProviderStrategy("gemini", db.ProviderStrategy{
		RotateStrategy: "round-robin",
		StickyLimit:    1,
	}); err != nil {
		t.Fatalf("SetProviderStrategy: %v", err)
	}
	h := NewChatHandler(repo)
	body := []byte(`{"model":"gemini-2.5-flash","messages":[{"role":"user","content":"hi"}]}`)

	for range 2 {
		if err := h.handleAccountFallback(context.Background(), httptest.NewRecorder(), "gemini", "gemini-2.5-flash", "", body, false, false, "/v1/chat/completions"); err != nil {
			t.Fatalf("handleAccountFallback: %v", err)
		}
	}
	if hits1.Load() != 0 || hits2.Load() != 1 || hits3.Load() != 1 {
		t.Fatalf("hits = (%d, %d, %d), want (0, 1, 1)", hits1.Load(), hits2.Load(), hits3.Load())
	}
}
