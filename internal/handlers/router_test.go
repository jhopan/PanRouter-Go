package handlers

import (
	"bytes"
	"database/sql"
	json "encoding/json/v2"
	"net/http"
	"net/http/httptest"
	"os"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/go-chi/chi/v5"

	"panrouter/proxy/internal/auth"
	"panrouter/proxy/internal/db"
	"panrouter/proxy/internal/dbtest"
	"panrouter/proxy/internal/providers"
)

func setupTestDB(t *testing.T) (*sql.DB, func()) {
	tmpFile, err := os.CreateTemp("", "test_router_*.sqlite")
	if err != nil {
		t.Fatalf("failed to create temp file: %v", err)
	}
	tmpFile.Close()

	database, err := db.OpenDatabase(tmpFile.Name())
	if err != nil {
		os.Remove(tmpFile.Name())
		t.Fatalf("OpenDatabase failed: %v", err)
	}
	if err := dbtest.CreateTables(database); err != nil {
		database.Close()
		os.Remove(tmpFile.Name())
		t.Fatalf("CreateTables failed: %v", err)
	}

	cleanup := func() {
		database.Close()
		os.Remove(tmpFile.Name())
	}
	return database, cleanup
}

func TestSetupRoutes(t *testing.T) {
	database, cleanup := setupTestDB(t)
	defer cleanup()

	repo := db.NewRepo(database)
	r := chi.NewRouter()
	SetupRoutes(r, repo, nil)

	req := httptest.NewRequest("POST", "/chat/completions", nil)
	w := httptest.NewRecorder()
	r.ServeHTTP(w, req)
	if w.Code == http.StatusMethodNotAllowed || w.Code == http.StatusNotFound {
		t.Errorf("expected /chat/completions route to be registered, got status %d", w.Code)
	}
}
func TestSetupRoutes_OAuthEndpointsMounted(t *testing.T) {
	database, cleanup := setupTestDB(t)
	defer cleanup()

	repo := db.NewRepo(database)
	r := chi.NewRouter()
	SetupRoutes(r, repo, nil)

	endpoints := []struct {
		method string
		path   string
	}{
		{"POST", "/api/oauth/freebuff/initiate"},
		{"POST", "/api/oauth/freebuff/poll"},
		{"GET", "/api/oauth/freebuff/session"},
		{"POST", "/api/oauth/freebuff/session/switch"},
		{"GET", "/api/oauth/antigravity/authorize"},
		{"POST", "/api/oauth/antigravity/exchange"},
	}

	for _, ep := range endpoints {
		req := httptest.NewRequest(ep.method, ep.path, nil)
		w := httptest.NewRecorder()
		r.ServeHTTP(w, req)
		if w.Code == http.StatusNotFound {
			t.Errorf("expected %s %s route to be registered, got 404", ep.method, ep.path)
		}
	}
}

func TestSetupServerRouter_PprofUnauthenticated(t *testing.T) {
	t.Setenv("PPROF_ENABLED", "true")
	database, cleanup := setupTestDB(t)
	defer cleanup()

	repo := db.NewRepo(database)
	r := chi.NewRouter()
	SetupServerRouter(r, repo, nil)

	paths := []string{
		"/debug/pprof/",
		"/debug/pprof/cmdline",
		"/debug/pprof/profile",
		"/debug/pprof/symbol",
		"/debug/pprof/trace",
		"/debug/pprof/heap",
		"/debug/pprof/goroutine",
	}

	// 1. Anonymous request must be rejected with 401 Unauthorized (issue #126)
	for _, path := range paths {
		req := httptest.NewRequest("GET", path, nil)
		w := httptest.NewRecorder()
		r.ServeHTTP(w, req)
		if w.Code != http.StatusUnauthorized {
			t.Errorf("expected anonymous %s to return 401 Unauthorized when PPROF_ENABLED=true, got %d", path, w.Code)
		}
	}

	// 2. Client API key must also be rejected with 401 Unauthorized (RequireAdminAuth rejects API keys)
	for _, path := range paths {
		req := httptest.NewRequest("GET", path, nil)
		req.Header.Set("Authorization", "Bearer sk-test-client-key")
		w := httptest.NewRecorder()
		r.ServeHTTP(w, req)
		if w.Code != http.StatusUnauthorized {
			t.Errorf("expected client API key on %s to return 401 Unauthorized, got %d", path, w.Code)
		}
	}
}

func TestSetupServerRouter_PprofAuthenticated(t *testing.T) {
	t.Setenv("PPROF_ENABLED", "true")
	t.Setenv("JWT_SECRET", "router-test-secret")
	database, cleanup := setupTestDB(t)
	defer cleanup()

	repo := db.NewRepo(database)
	r := chi.NewRouter()
	SetupServerRouter(r, repo, nil)

	token, err := auth.Sign("router-test-secret", time.Now())
	if err != nil {
		t.Fatalf("sign session token: %v", err)
	}

	paths := []string{"/debug/pprof/", "/debug/pprof/heap", "/debug/pprof/goroutine"}

	// 1. Valid admin session cookie -> 200 OK
	for _, path := range paths {
		req := httptest.NewRequest("GET", path, nil)
		req.AddCookie(&http.Cookie{Name: auth.CookieName, Value: token})
		w := httptest.NewRecorder()
		r.ServeHTTP(w, req)
		if w.Code != http.StatusOK {
			t.Errorf("expected admin session cookie on %s to return 200 OK, got %d", path, w.Code)
		}
	}

	// 2. Valid CLI token -> 200 OK
	for _, path := range paths {
		req := httptest.NewRequest("GET", path, nil)
		req.Header.Set(auth.CLITokenHeader, auth.CLIToken())
		w := httptest.NewRecorder()
		r.ServeHTTP(w, req)
		if w.Code != http.StatusOK {
			t.Errorf("expected CLI token on %s to return 200 OK, got %d", path, w.Code)
		}
	}
}

func TestSetupServerRouter_PprofDisabledByDefault(t *testing.T) {
	t.Setenv("PPROF_ENABLED", "false")
	t.Setenv("JWT_SECRET", "router-test-secret")
	database, cleanup := setupTestDB(t)
	defer cleanup()

	repo := db.NewRepo(database)
	r := chi.NewRouter()
	SetupServerRouter(r, repo, nil)

	token, err := auth.Sign("router-test-secret", time.Now())
	if err != nil {
		t.Fatalf("sign session token: %v", err)
	}

	for _, path := range []string{"/debug/pprof/", "/debug/pprof/cmdline", "/debug/pprof/profile"} {
		// Anonymous request -> 404
		req := httptest.NewRequest("GET", path, nil)
		w := httptest.NewRecorder()
		r.ServeHTTP(w, req)
		if w.Code != http.StatusNotFound {
			t.Errorf("expected anonymous %s to return 404 Not Found by default, got %d", path, w.Code)
		}

		// Authenticated request -> 404 (not mounted at all)
		authReq := httptest.NewRequest("GET", path, nil)
		authReq.AddCookie(&http.Cookie{Name: auth.CookieName, Value: token})
		authW := httptest.NewRecorder()
		r.ServeHTTP(authW, authReq)
		if authW.Code != http.StatusNotFound {
			t.Errorf("expected authenticated %s to return 404 Not Found by default, got %d", path, authW.Code)
		}
	}
}
func TestSetupServerRouter_VersionPublic(t *testing.T) {
	database, cleanup := setupTestDB(t)
	defer cleanup()

	repo := db.NewRepo(database)
	r := chi.NewRouter()
	SetupServerRouter(r, repo, nil)

	// Sidebar polls /api/version on every dashboard page including /login,
	// before any session or API key exists (upstream PUBLIC_API_PATHS).
	for _, path := range []string{"/version", "/api/version", "/api/version/status", "/api/version/check"} {
		req := httptest.NewRequest("GET", path, nil)
		w := httptest.NewRecorder()
		r.ServeHTTP(w, req)
		if w.Code == http.StatusUnauthorized || w.Code == http.StatusNotFound {
			t.Errorf("expected %s to be public, got %d", path, w.Code)
		}
	}
}

func TestSetupServerRouter_SPARoutes(t *testing.T) {
	database, cleanup := setupTestDB(t)
	defer cleanup()

	repo := db.NewRepo(database)
	r := chi.NewRouter()
	SetupServerRouter(r, repo, nil)

	// Unauthenticated with no settings row: login is required, so /dashboard
	// pages redirect to /login (upstream dashboardGuard) while the other SPA
	// aliases still serve the shell (the SPA shows the login screen itself).
	guardedPaths := []string{
		"/dashboard",
		"/dashboard/combos",
		"/dashboard/providers",
		"/dashboard/terminal",
		"/dashboard/usage",
		"/dashboard/quota",
	}
	for _, p := range guardedPaths {
		req := httptest.NewRequest("GET", p, nil)
		w := httptest.NewRecorder()
		r.ServeHTTP(w, req)
		if w.Code != http.StatusFound {
			t.Errorf("expected GET %s to redirect to /login, got %d", p, w.Code)
		}
		if loc := w.Header().Get("Location"); loc != "/login" {
			t.Errorf("expected GET %s Location /login, got %q", p, loc)
		}
	}

	spaPaths := []string{
		"/login",
		"/connections",
		"/combos",
		"/analytics",
		"/terminal",
		"/keys",
		"/settings",
		"/providers",
		"/usage",
		"/quota",
	}
	for _, p := range spaPaths {
		req := httptest.NewRequest("GET", p, nil)
		w := httptest.NewRecorder()
		r.ServeHTTP(w, req)
		if w.Code != http.StatusOK {
			t.Errorf("expected GET %s to return 200, got %d (Location: %s): %s", p, w.Code, w.Header().Get("Location"), w.Body.String())
		}
	}

	// Ensure static assets work
	reqAsset := httptest.NewRequest("GET", "/providers/anthropic.png", nil)
	wAsset := httptest.NewRecorder()
	r.ServeHTTP(wAsset, reqAsset)
	if wAsset.Code != http.StatusOK {
		t.Errorf("expected GET /providers/anthropic.png to return 200, got %d", wAsset.Code)
	}

	// PWA shell files referenced by index.html must be served at root
	for _, p := range []string{"/sw.js", "/manifest.webmanifest", "/manifest.json"} {
		req := httptest.NewRequest("GET", p, nil)
		w := httptest.NewRecorder()
		r.ServeHTTP(w, req)
		if w.Code != http.StatusOK {
			t.Errorf("expected GET %s to return 200, got %d", p, w.Code)
		}
	}

	// Ensure non-existent static assets return 404
	reqMissing := httptest.NewRequest("GET", "/assets/missing.js", nil)
	wMissing := httptest.NewRecorder()
	r.ServeHTTP(wMissing, reqMissing)
	if wMissing.Code != http.StatusNotFound {
		t.Errorf("expected GET /assets/missing.js to return 404, got %d", wMissing.Code)
	}

	// Ensure API endpoints like /api/settings are NOT shadowed by SPA handler
	reqAPI := httptest.NewRequest("GET", "/api/settings", nil)
	wAPI := httptest.NewRecorder()
	r.ServeHTTP(wAPI, reqAPI)
	// When no API keys exist in test DB, RequireApiKey allows or denies based on settings
	if wAPI.Code == http.StatusNotFound {
		t.Errorf("expected /api/settings to be handled by API handler, not 404")
	}
}

func TestConsoleLogsRoutesUseDashboardSessionGate(t *testing.T) {
	database, cleanup := setupTestDB(t)
	defer cleanup()
	repo := db.NewRepo(database)
	r := chi.NewRouter()
	SetupServerRouter(r, repo, nil)

	anonymous := httptest.NewRequest(http.MethodGet, "/api/translator/console-logs", nil)
	rec := httptest.NewRecorder()
	r.ServeHTTP(rec, anonymous)
	if rec.Code != http.StatusUnauthorized {
		t.Fatalf("anonymous console request status = %d", rec.Code)
	}

	var body map[string]map[string]any
	if err := json.Unmarshal(rec.Body.Bytes(), &body); err != nil {
		t.Fatalf("decode error: %v", err)
	}
	if body["error"]["message"] == "" {
		t.Fatalf("missing nested error message: %s", rec.Body.String())
	}
	// A valid engine key must not unlock operational logs.
	keyReq := httptest.NewRequest(http.MethodGet, "/api/translator/console-logs", nil)
	keyReq.Header.Set("Authorization", "Bearer test-api-key")
	if _, err := database.Exec(`INSERT INTO apiKeys (id, key, name, isActive, createdAt) VALUES ('console-test', 'test-api-key', 'test', 1, '2026-01-01T00:00:00Z')`); err != nil {
		t.Fatalf("seed key: %v", err)
	}
	rec = httptest.NewRecorder()
	r.ServeHTTP(rec, keyReq)
	if rec.Code != http.StatusUnauthorized {
		t.Fatalf("engine key console request status = %d", rec.Code)
	}

	// requireLogin=false matches upstream's permissive dashboard guard.
	if err := repo.UpdateSettingsRaw(map[string]any{"requireLogin": false}); err != nil {
		t.Fatalf("update settings: %v", err)
	}
	rec = httptest.NewRecorder()
	r.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/api/translator/console-logs", nil))
	if rec.Code != http.StatusOK {
		t.Fatalf("open dashboard console request status = %d", rec.Code)
	}
}

// TestSetupServerRouter_ModelTestDashboardSession — POST /api/models/test is a
// dashboard endpoint (upstream src/app/api/models/test/route.js behind
// dashboardGuard): a valid login session must pass the guard, an anonymous
// request must still get 401.
func TestSetupServerRouter_ModelTestDashboardSession(t *testing.T) {
	t.Setenv("JWT_SECRET", "router-test-secret")
	database, cleanup := setupTestDB(t)
	defer cleanup()

	repo := db.NewRepo(database)
	r := chi.NewRouter()
	SetupServerRouter(r, repo, nil)

	// requireLogin defaults to on when no settings row exists.
	anon := httptest.NewRequest(http.MethodPost, "/api/models/test", bytes.NewReader([]byte(`{"model":"openai/gpt-4"}`)))
	anon.Header.Set("Content-Type", "application/json")
	anonRec := httptest.NewRecorder()
	r.ServeHTTP(anonRec, anon)
	if anonRec.Code != http.StatusUnauthorized {
		t.Fatalf("anonymous /api/models/test status = %d, want 401", anonRec.Code)
	}

	token, err := auth.Sign("router-test-secret", time.Now())
	if err != nil {
		t.Fatalf("sign session token: %v", err)
	}
	sess := httptest.NewRequest(http.MethodPost, "/api/models/test", bytes.NewReader([]byte(`{"model":"openai/gpt-4"}`)))
	sess.Header.Set("Content-Type", "application/json")
	sess.AddCookie(&http.Cookie{Name: auth.CookieName, Value: token})
	sessRec := httptest.NewRecorder()
	r.ServeHTTP(sessRec, sess)
	if sessRec.Code != http.StatusOK {
		t.Fatalf("session-authenticated /api/models/test status = %d, want 200 (ping outcome, not auth 401): %s", sessRec.Code, sessRec.Body.String())
	}
}

// TestSetupServerRouter_CLIToolsStatusIsADashboardRead pins that
// /api/cli-tools/all-statuses sits behind RequireDashboardAuth. The SPA calls
// it with the session cookie, never an LLM API key; when it was registered
// inside SetupRoutes (the RequireApiKey group) every dashboard call returned
// 401 and the CLI Tools view bounced back to the endpoint tab.
func TestSetupServerRouter_CLIToolsStatusIsADashboardRead(t *testing.T) {
	t.Setenv("JWT_SECRET", "router-test-secret")

	database, cleanup := setupTestDB(t)
	defer cleanup()

	repo := db.NewRepo(database)
	r := chi.NewRouter()
	SetupServerRouter(r, repo, nil)

	// requireLogin defaults to on with no settings row, so anonymous is denied.
	anonRec := httptest.NewRecorder()
	r.ServeHTTP(anonRec, httptest.NewRequest(http.MethodGet, "/api/cli-tools/all-statuses", nil))
	if anonRec.Code != http.StatusUnauthorized {
		t.Fatalf("anonymous /api/cli-tools/all-statuses status = %d, want 401: %s", anonRec.Code, anonRec.Body.String())
	}

	token, err := auth.Sign("router-test-secret", time.Now())
	if err != nil {
		t.Fatalf("sign session token: %v", err)
	}
	sess := httptest.NewRequest(http.MethodGet, "/api/cli-tools/all-statuses", nil)
	sess.AddCookie(&http.Cookie{Name: auth.CookieName, Value: token})
	sessRec := httptest.NewRecorder()
	r.ServeHTTP(sessRec, sess)
	if sessRec.Code != http.StatusOK {
		t.Fatalf("session-authenticated /api/cli-tools/all-statuses status = %d, want 200 (not auth 401): %s", sessRec.Code, sessRec.Body.String())
	}
	if !strings.Contains(sessRec.Body.String(), "claude") {
		t.Errorf("expected a per-tool status map, got %s", sessRec.Body.String())
	}
}

// TestSetupServerRouter_CLIToolsStatusAPIKeyAliasUnchanged keeps the unprefixed
// /cli-tools/all-statuses alias on the API-key group, where external callers
// expect it. Moving the /api/ alias out must not drag this one along.
func TestSetupServerRouter_CLIToolsStatusAPIKeyAliasUnchanged(t *testing.T) {
	t.Setenv("JWT_SECRET", "router-test-secret")

	database, cleanup := setupTestDB(t)
	defer cleanup()

	repo := db.NewRepo(database)
	r := chi.NewRouter()
	SetupServerRouter(r, repo, nil)

	// No API key is configured, so the API-key group rejects rather than 404s.
	// A 404 would mean the alias vanished instead of being gated.
	rec := httptest.NewRecorder()
	r.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/cli-tools/all-statuses", nil))
	if rec.Code == http.StatusNotFound {
		t.Fatal("/cli-tools/all-statuses disappeared; it must stay registered on the API-key group")
	}
}

// TestSetupServerRouter_ClaudeResetGrantIsLive pins that the Claude reset-grant
// route is registered on the router the server actually mounts.
//
// The Codex reset-credit routes first shipped registered only in
// dashboard.RegisterRoutes — the table the dashboard tests mount — so every
// handler test passed while the real gateway answered 404. This route must not
// repeat that: the request below carries an empty grant id, which the handler
// refuses locally before any upstream call (spending a grant is irreversible),
// so a 400 proves the route reached the handler while a 404 would prove it did
// not.
func TestSetupServerRouter_ClaudeResetGrantIsLive(t *testing.T) {
	t.Setenv("JWT_SECRET", "router-test-secret")

	database, cleanup := setupTestDB(t)
	defer cleanup()

	repo := db.NewRepo(database)
	now := "2026-07-18T00:00:00Z"
	if _, err := database.Exec(
		`INSERT INTO providerConnections (id, provider, authType, name, email, priority, isActive, data, createdAt, updatedAt)
		 VALUES ('claude-1', 'claude', 'oauth', 'Claude', '', 1, 1, ?, ?, ?)`,
		`{"accessToken":"fake"}`, now, now,
	); err != nil {
		t.Fatalf("seed connection: %v", err)
	}

	r := chi.NewRouter()
	SetupServerRouter(r, repo, nil)

	token, err := auth.Sign("router-test-secret", time.Now())
	if err != nil {
		t.Fatalf("sign session token: %v", err)
	}
	req := httptest.NewRequest(http.MethodGet, "/api/usage/claude-1/claude-reset", nil)
	req.AddCookie(&http.Cookie{Name: auth.CookieName, Value: token})
	rec := httptest.NewRecorder()
	r.ServeHTTP(rec, req)

	if rec.Code == http.StatusNotFound {
		t.Fatalf("GET /api/usage/claude-1/claude-reset is not registered on the production router: %s",
			rec.Body.String())
	}
	// The fake token makes the upstream call fail; any answer that is not a 404
	// proves the route reached the handler on the table production mounts.
	if rec.Code != http.StatusBadGateway {
		t.Logf("status = %d (body: %s)", rec.Code, rec.Body.String())
	}
}

// TestSetupServerRouter_BulkProxyIsLive pins that POST /api/connections/bulk-proxy
// is registered on the router production mounts. It first shipped only in
// dashboard.RegisterRoutes (tests-only table), so every handler test passed
// while the real gateway answered 404 and Apply Proxy failed every time.
func TestSetupServerRouter_BulkProxyIsLive(t *testing.T) {
	t.Setenv("JWT_SECRET", "router-test-secret")

	database, cleanup := setupTestDB(t)
	defer cleanup()

	repo := db.NewRepo(database)
	now := "2026-07-18T00:00:00Z"
	if _, err := database.Exec(`CREATE TABLE IF NOT EXISTS proxyPools (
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
		 VALUES ('pool-a', 1, NULL, ?, ?, ?)`,
		`{"name":"WARP-1","proxyUrl":"http://100.64.0.1:3101","type":"http"}`, now, now,
	); err != nil {
		t.Fatalf("seed proxy pool: %v", err)
	}
	if _, err := database.Exec(
		`INSERT INTO providerConnections (id, provider, authType, name, email, priority, isActive, data, createdAt, updatedAt)
		 VALUES ('agnes-1', 'agnes', 'apikey', 'key 1', '', 1, 1, ?, ?, ?)`,
		`{"apiKey":"sk-test"}`, now, now,
	); err != nil {
		t.Fatalf("seed connection: %v", err)
	}

	r := chi.NewRouter()
	SetupServerRouter(r, repo, nil)

	token, err := auth.Sign("router-test-secret", time.Now())
	if err != nil {
		t.Fatalf("sign session token: %v", err)
	}
	body := `{"assignments":[{"id":"agnes-1","proxyPoolId":"pool-a"}]}`
	req := httptest.NewRequest(http.MethodPost, "/api/connections/bulk-proxy", strings.NewReader(body))
	req.Header.Set("Content-Type", "application/json")
	req.AddCookie(&http.Cookie{Name: auth.CookieName, Value: token})
	rec := httptest.NewRecorder()
	r.ServeHTTP(rec, req)

	if rec.Code == http.StatusNotFound || strings.Contains(rec.Body.String(), "404 page not found") {
		t.Fatalf("POST /api/connections/bulk-proxy is not registered on the production router: %s", rec.Body.String())
	}
	if rec.Code != http.StatusOK {
		t.Fatalf("POST /api/connections/bulk-proxy status = %d, want 200 (body: %s)", rec.Code, rec.Body.String())
	}

	conn, err := repo.GetProviderConnectionByID("agnes-1")
	if err != nil || conn == nil {
		t.Fatalf("reload connection: conn=%v err=%v", conn, err)
	}
	var data map[string]any
	if err := json.Unmarshal([]byte(conn.Data), &data); err != nil {
		t.Fatalf("parse connection data: %v", err)
	}
	if data["proxyPoolId"] != "pool-a" {
		t.Errorf("proxyPoolId = %v, want pool-a", data["proxyPoolId"])
	}
}

// TestSetupServerRouter_CodexResetCreditsAreLive pins that the reset-credit
// routes are registered on the router the server actually mounts.
//
// They were first added only to dashboard.RegisterRoutes, which the dashboard
// tests use but SetupServerRouter does not — so every handler test passed
// while the real gateway answered 404 and the button did nothing. This is
// the same failure shape as the CLI Tools regression above: a route wired into
// the table the tests exercise rather than the one production mounts.
func TestSetupServerRouter_CodexResetCreditsAreLive(t *testing.T) {
	t.Setenv("JWT_SECRET", "router-test-secret")

	database, cleanup := setupTestDB(t)
	defer cleanup()

	repo := db.NewRepo(database)
	now := "2026-07-18T00:00:00Z"
	if _, err := database.Exec(
		`INSERT INTO providerConnections (id, provider, authType, name, email, priority, isActive, data, createdAt, updatedAt)
		 VALUES ('codex-1', 'codex', 'oauth', 'Codex', '', 1, 1, ?, ?, ?)`,
		`{"accessToken":"fake","providerSpecificData":{"chatgptAccountId":"acct-1"}}`, now, now,
	); err != nil {
		t.Fatalf("seed connection: %v", err)
	}

	r := chi.NewRouter()
	SetupServerRouter(r, repo, nil)

	token, err := auth.Sign("router-test-secret", time.Now())
	if err != nil {
		t.Fatalf("sign session token: %v", err)
	}
	authed := func(method, path string) *httptest.ResponseRecorder {
		req := httptest.NewRequest(method, path, nil)
		req.AddCookie(&http.Cookie{Name: auth.CookieName, Value: token})
		rec := httptest.NewRecorder()
		r.ServeHTTP(rec, req)
		return rec
	}

	for _, tc := range []struct{ method, path string }{
		{http.MethodGet, "/api/usage/codex-1/codex-reset-credits"},
		{http.MethodPost, "/api/usage/codex-1/codex-reset-credits"},
	} {
		rec := authed(tc.method, tc.path)
		// The token is fake, so the wham call is expected to fail. Anything
		// that is not a 404 proves the route reached the handler; chi's
		// unmatched-route body is the tell.
		if rec.Code == http.StatusNotFound {
			t.Errorf("%s %s is not registered on the production router: %s",
				tc.method, tc.path, rec.Body.String())
		}
		if strings.Contains(rec.Body.String(), "404 page not found") {
			t.Errorf("%s %s fell through to chi's not-found handler", tc.method, tc.path)
		}
	}

	// Anonymous callers must still be stopped by the dashboard gate rather
	// than reaching the handler.
	rec := httptest.NewRecorder()
	r.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/api/usage/codex-1/codex-reset-credits", nil))
	if rec.Code != http.StatusUnauthorized {
		t.Errorf("anonymous status = %d, want 401", rec.Code)
	}
}

// TestHealthAndShutdownAliasesShareOneHandler pins the two route spellings to
// the handler upstream registers, rather than to a second copy that could
// drift. chi.Walk hands back the registered handler, so pointer identity is the
// assertion: one function behind both paths. The health pair is also served,
// comparing status and body byte for byte.
//
// The shutdown pair is not served here. HandleShutdown schedules a real
// process stop half a second after it replies, which no test should trigger.
func TestHealthAndShutdownAliasesShareOneHandler(t *testing.T) {
	t.Setenv("JWT_SECRET", "router-test-secret")

	database, cleanup := setupTestDB(t)
	defer cleanup()

	repo := db.NewRepo(database)
	r := chi.NewRouter()
	SetupServerRouter(r, repo, nil)

	handlers := map[string]http.Handler{}
	if err := chi.Walk(r, func(method, route string, handler http.Handler, _ ...func(http.Handler) http.Handler) error {
		handlers[method+" "+route] = handler
		return nil
	}); err != nil {
		t.Fatalf("walk routes: %v", err)
	}

	sameHandler := func(left, right string) {
		t.Helper()
		lh, lok := handlers[left]
		rh, rok := handlers[right]
		if !lok {
			t.Fatalf("%s is not registered", left)
		}
		if !rok {
			t.Fatalf("%s is not registered", right)
		}
		if reflect.ValueOf(lh).Pointer() != reflect.ValueOf(rh).Pointer() {
			t.Errorf("%s and %s do not share one handler", left, right)
		}
	}
	sameHandler("GET /health", "GET /api/health")
	sameHandler("POST /api/version/shutdown", "POST /api/shutdown")

	serve := func(path string) (int, string) {
		rec := httptest.NewRecorder()
		r.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, path, nil))
		return rec.Code, rec.Body.String()
	}
	legacyCode, legacyBody := serve("/health")
	upstreamCode, upstreamBody := serve("/api/health")
	if legacyCode != upstreamCode || legacyBody != upstreamBody {
		t.Errorf("/health answered %d %q, /api/health answered %d %q",
			legacyCode, legacyBody, upstreamCode, upstreamBody)
	}
	if upstreamCode != http.StatusOK || upstreamBody != `{"status":"ok"}` {
		t.Errorf("/api/health answered %d %q, want 200 {\"status\":\"ok\"}", upstreamCode, upstreamBody)
	}
}

// TestUsageResetOldNamesAreGone proves the rename, not an alias: the invented
// paths this repo used before the port answer 404 on the production router, so
// a client still calling them fails loudly instead of silently using a route
// the next release could delete.
func TestUsageResetOldNamesAreGone(t *testing.T) {
	t.Setenv("JWT_SECRET", "router-test-secret")

	database, cleanup := setupTestDB(t)
	defer cleanup()

	repo := db.NewRepo(database)
	r := chi.NewRouter()
	SetupServerRouter(r, repo, nil)

	for _, tc := range []struct{ method, path string }{
		{http.MethodGet, "/api/usage/codex-1/reset-credits"},
		{http.MethodPost, "/api/usage/codex-1/reset-credits/consume"},
		{http.MethodGet, "/api/usage/claude-1/claude-reset-credits"},
		{http.MethodPost, "/api/usage/claude-1/claude-reset-credits/consume"},
	} {
		rec := httptest.NewRecorder()
		r.ServeHTTP(rec, httptest.NewRequest(tc.method, tc.path, nil))
		if rec.Code != http.StatusNotFound {
			t.Errorf("%s %s answered %d, want 404 after the rename",
				tc.method, tc.path, rec.Code)
		}
	}
}

// TestSetupServerRouter_FreePiConnectRoutesAreLive pins that the free-pi sign-in
// and ad routes answer on the table production mounts.
//
// Every free-pi handler had a unit test that called it directly, so the whole
// suite passed while no route table registered a single one of them. The
// dashboard's "Connect Free Pi" dialog fetched /api/oauth/free-pi/consent, took
// Go's own plain-text `404 page not found` as the terms text — rendering it
// verbatim in the consent box with an empty version beside it — and the
// "Accept and sign in" button could only 404 as well.
func TestSetupServerRouter_FreePiConnectRoutesAreLive(t *testing.T) {
	t.Setenv("JWT_SECRET", "router-test-secret")

	database, cleanup := setupTestDB(t)
	defer cleanup()

	repo := db.NewRepo(database)
	r := chi.NewRouter()
	SetupServerRouter(r, repo, nil)

	token, err := auth.Sign("router-test-secret", time.Now())
	if err != nil {
		t.Fatalf("sign session token: %v", err)
	}
	call := func(method, path, body string) *httptest.ResponseRecorder {
		req := httptest.NewRequest(method, path, strings.NewReader(body))
		req.Header.Set("Content-Type", "application/json")
		req.AddCookie(&http.Cookie{Name: auth.CookieName, Value: token})
		rec := httptest.NewRecorder()
		r.ServeHTTP(rec, req)
		return rec
	}

	// The consent gate answers with the wording AND the version it records.
	rec := call(http.MethodGet, "/api/oauth/free-pi/consent", "")
	if rec.Code != http.StatusOK {
		t.Fatalf("GET /api/oauth/free-pi/consent = %d, want 200 (body: %s)", rec.Code, rec.Body.String())
	}
	if !strings.Contains(rec.Body.String(), `"version":"`+providers.FreePiConsentVersion+`"`) {
		t.Errorf("consent response carries no version: %s", rec.Body.String())
	}

	// The device login refuses an unasserted consent in the handler, so a 400
	// proves the request reached it — the router's own answer would be a 404.
	if rec := call(http.MethodPost, "/api/oauth/free-pi/initiate", `{}`); rec.Code != http.StatusBadRequest {
		t.Errorf("POST /api/oauth/free-pi/initiate = %d, want 400 (consent gate); body: %s", rec.Code, rec.Body.String())
	}
	// An unknown session id is refused with 410 ("start again"), which only the
	// handler produces.
	if rec := call(http.MethodPost, "/api/oauth/free-pi/poll", `{"sessionId":"never-started"}`); rec.Code != http.StatusGone {
		t.Errorf("POST /api/oauth/free-pi/poll = %d, want 410; body: %s", rec.Code, rec.Body.String())
	}
	if rec := call(http.MethodPost, "/api/oauth/free-pi/session/reset", `{}`); rec.Code != http.StatusBadRequest {
		t.Errorf("POST /api/oauth/free-pi/session/reset = %d, want 400 (connectionId required); body: %s", rec.Code, rec.Body.String())
	}

	// The ad gate answers from the handler (a JSON 404 naming the missing
	// connection) rather than from the router.
	rec = call(http.MethodGet, "/api/free-pi/ad?connectionId=nope", "")
	if !strings.Contains(rec.Body.String(), "no free-pi connection") {
		t.Errorf("GET /api/free-pi/ad did not reach the handler: %d %s", rec.Code, rec.Body.String())
	}
}
