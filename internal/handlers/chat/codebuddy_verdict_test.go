package chat

import (
	"context"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"panrouter/proxy/internal/db"
	"panrouter/proxy/internal/handlerutil"
	"panrouter/proxy/internal/providers"
)

// codebuddyCompletionJSON is the healthy answer the second account serves.
const codebuddyCompletionJSON = `{"id":"chatcmpl-1","object":"chat.completion","created":0,` +
	`"model":"claude-opus-4-6","choices":[{"index":0,` +
	`"message":{"role":"assistant","content":"ok"},"finish_reason":"stop"}],` +
	`"usage":{"prompt_tokens":5,"completion_tokens":7,"total_tokens":12}}`

// CodeBuddy's two non-cooldown verdicts, through the real fallback loop.
//
// Ported from open-sse/executors/codebuddy-intl.js parseError and
// src/sse/handlers/chat.js: a request-level refusal must not lock or rotate an
// account, and a provider ban must park the account while the rest of the pool
// keeps its chance.

// TestHandleAccountFallback_RequestLevelRefusalDoesNotRotate pins 11128: the
// account is healthy and the request shape is not, so the second account must not
// be dialled and no lock may be written. Before this, the refusal escalated to a
// 1800s model lock on a healthy account.
func TestHandleAccountFallback_RequestLevelRefusalDoesNotRotate(t *testing.T) {
	var first, second atomic.Int32
	var paths []string
	upstreamA := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		first.Add(1)
		paths = append(paths, r.URL.Path)
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusForbidden)
		_, _ = w.Write([]byte(`{"code":11128,"msg":"request illegal"}`))
	}))
	t.Cleanup(func() { t.Logf("upstreamA paths: %v", paths) })
	defer upstreamA.Close()
	upstreamB := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		second.Add(1)
		w.WriteHeader(http.StatusOK)
		_, _ = w.Write([]byte(codebuddyCompletionJSON))
	}))
	defer upstreamB.Close()

	database, cleanup := setupChatTestDB(t)
	defer cleanup()
	if _, err := database.Exec(`DELETE FROM providerConnections`); err != nil {
		t.Fatalf("clear seeded connections: %v", err)
	}
	seedConnDB(t, database, "codebuddy-intl", "cb-intl-a", "sk-a", upstreamA.URL)
	seedConnDB(t, database, "codebuddy-intl", "cb-intl-b", "sk-b", upstreamB.URL)

	repo := db.NewRepo(database)
	h := NewChatHandler(repo)

	rec := httptest.NewRecorder()
	err := h.handleAccountFallback(context.Background(), rec, "codebuddy-intl", "claude-opus-4-6", "",
		[]byte(`{"model":"claude-opus-4-6","messages":[{"role":"user","content":"hi"}]}`),
		false, false, "/v1/chat/completions")
	if err == nil {
		t.Fatal("a refused request must surface, not be answered by another account")
	}
	if got := first.Load(); got != 1 {
		t.Errorf("first account dialled %d times, want 1", got)
	}
	if got := second.Load(); got != 0 {
		t.Errorf("second account dialled %d times, want 0 — a request-level refusal fails on every account", got)
	}

	locked, lerr := repo.IsConnectionModelLocked("cb-intl-a", "claude-opus-4-6")
	if lerr != nil {
		t.Fatalf("IsConnectionModelLocked: %v", lerr)
	}
	if locked {
		t.Error("a request-level refusal must not lock the healthy account")
	}
	var raw string
	if qerr := database.QueryRow(`SELECT data FROM providerConnections WHERE id = 'cb-intl-a'`).Scan(&raw); qerr != nil {
		t.Fatalf("read connection data: %v", qerr)
	}
	if until, ok := db.ConnectionCooldownUntil(raw); ok {
		t.Errorf("account parked until %v on a request-level refusal: %s", until, raw)
	}
}

// TestHandleAccountFallback_AccountBanParksAndKeepsRotating pins 11140: the
// account is parked for the ban window, the NEXT account is dialled, and the
// request still succeeds. Stopping the rotation after a ban failed a request the
// pool could serve.
func TestHandleAccountFallback_AccountBanParksAndKeepsRotating(t *testing.T) {
	var first, second atomic.Int32
	upstreamA := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		first.Add(1)
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusForbidden)
		_, _ = w.Write([]byte(`{"code":11140,"msg":"request illegal","displayMsg":{"en":"Your account has been restricted due to unusual activity"}}`))
	}))
	defer upstreamA.Close()
	upstreamB := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		second.Add(1)
		w.WriteHeader(http.StatusOK)
		_, _ = w.Write([]byte(codebuddyCompletionJSON))
	}))
	defer upstreamB.Close()

	database, cleanup := setupChatTestDB(t)
	defer cleanup()
	if _, err := database.Exec(`DELETE FROM providerConnections`); err != nil {
		t.Fatalf("clear seeded connections: %v", err)
	}
	seedConnDB(t, database, "codebuddy-intl", "cb-ban-a", "sk-a", upstreamA.URL)
	seedConnDB(t, database, "codebuddy-intl", "cb-ban-b", "sk-b", upstreamB.URL)

	repo := db.NewRepo(database)
	h := NewChatHandler(repo)

	started := time.Now()
	rec := httptest.NewRecorder()
	err := h.handleAccountFallback(context.Background(), rec, "codebuddy-intl", "claude-opus-4-6", "",
		[]byte(`{"model":"claude-opus-4-6","messages":[{"role":"user","content":"hi"}]}`),
		false, false, "/v1/chat/completions")
	if err != nil {
		t.Fatalf("the pool had a healthy account, so the turn must succeed: %v", err)
	}
	if got := second.Load(); got != 1 {
		t.Errorf("second account dialled %d times, want 1 — a ban must not end the rotation", got)
	}
	// The rotation is spaced (upstream ACCOUNT_ROTATION_DELAY_MS): answering a ban
	// by dialling the next account in the same millisecond is the automation
	// pattern the ban was issued for.
	if elapsed := time.Since(started); elapsed < accountRotationDelay {
		t.Errorf("rotation took %v, want at least %v between a ban and the next account", elapsed, accountRotationDelay)
	}

	var raw string
	if qerr := database.QueryRow(`SELECT data FROM providerConnections WHERE id = 'cb-ban-a'`).Scan(&raw); qerr != nil {
		t.Fatalf("read connection data: %v", qerr)
	}
	if !strings.Contains(raw, "bannedUntil") || !strings.Contains(raw, "unusual activity") {
		t.Errorf("the ban was not recorded with its reason: %s", raw)
	}
	// The dashboard renders lastError and errorCode, so a ban has to carry both —
	// otherwise the operator sees an account in error with no cause.
	if !strings.Contains(raw, "Banned by the provider until") {
		t.Errorf("the ban is not visible to the dashboard: %s", raw)
	}
	if !strings.Contains(raw, `"errorCode":403`) {
		t.Errorf("the upstream status is missing from the row: %s", raw)
	}
	until, ok := db.ConnectionBlockedUntil(raw)
	if !ok {
		t.Fatalf("banned account is not excluded from rotation: %s", raw)
	}
	if wait := time.Until(until); wait < providers.BannedAccountCooldown-time.Minute {
		t.Errorf("banned for %v, want the %v ban window", wait, providers.BannedAccountCooldown)
	}
}

// TestProbeRecordsCodeBuddyBanAndSkipsOnNextProbe pins both halves of probe
// handling for provider bans: a dashboard model test that discovers a 403 ban
// records bannedUntil/testStatus without pacing delays, and any subsequent
// probe skips the banned account instead of re-dialling it.
func TestProbeRecordsCodeBuddyBanAndSkipsOnNextProbe(t *testing.T) {
	var first, second atomic.Int32
	upstreamA := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		first.Add(1)
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusForbidden)
		_, _ = w.Write([]byte(`{"code":11140,"msg":"request illegal","displayMsg":{"en":"Your account has been restricted due to unusual activity"}}`))
	}))
	defer upstreamA.Close()
	upstreamB := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		second.Add(1)
		w.WriteHeader(http.StatusOK)
		_, _ = w.Write([]byte(codebuddyCompletionJSON))
	}))
	defer upstreamB.Close()

	database, cleanup := setupChatTestDB(t)
	defer cleanup()
	if _, err := database.Exec(`DELETE FROM providerConnections`); err != nil {
		t.Fatalf("clear seeded connections: %v", err)
	}
	seedConnDB(t, database, "codebuddy-intl", "cb-probe-ban-a", "sk-a", upstreamA.URL)
	seedConnDB(t, database, "codebuddy-intl", "cb-probe-ban-b", "sk-b", upstreamB.URL)

	repo := db.NewRepo(database)
	h := NewChatHandler(repo)
	ctx := handlerutil.WithProbeContext(context.Background())
	body := []byte(`{"model":"claude-opus-4-6","messages":[{"role":"user","content":"hi"}]}`)

	if err := h.handleAccountFallback(ctx, httptest.NewRecorder(), "codebuddy-intl", "claude-opus-4-6", "", body, false, false, "/v1/chat/completions"); err != nil {
		t.Fatalf("first probe failed: %v", err)
	}
	if first.Load() != 1 || second.Load() != 1 {
		t.Fatalf("first probe hits = (%d, %d), want (1, 1)", first.Load(), second.Load())
	}

	var raw string
	if qerr := database.QueryRow(`SELECT data FROM providerConnections WHERE id = 'cb-probe-ban-a'`).Scan(&raw); qerr != nil {
		t.Fatalf("read connection data: %v", qerr)
	}
	if !strings.Contains(raw, "bannedUntil") || !strings.Contains(raw, `"errorCode":403`) {
		t.Errorf("probe did not record provider ban on cb-probe-ban-a: %s", raw)
	}

	// Second probe must skip the already-banned account completely.
	if err := h.handleAccountFallback(ctx, httptest.NewRecorder(), "codebuddy-intl", "claude-opus-4-6", "", body, false, false, "/v1/chat/completions"); err != nil {
		t.Fatalf("second probe failed: %v", err)
	}
	if first.Load() != 1 {
		t.Errorf("banned account was re-dialled by second probe (%d hits, want 1)", first.Load())
	}
	if second.Load() != 2 {
		t.Errorf("healthy account hits = %d, want 2", second.Load())
	}
}

// TestHandleAccountFallback_SkipsBannedEvenWithForceFallbackAndRotation pins the
// reported bug: accounts 1-4 already marked banned (via bannedUntil, modelLock___all,
// or legacy 11140 lastError) must not be selected by forceFallback or round-robin.
func TestHandleAccountFallback_SkipsBannedEvenWithForceFallbackAndRotation(t *testing.T) {
	var banned1, banned2, banned3, banned4, healthy5 atomic.Int32
	mkBanned := func(c *atomic.Int32) *httptest.Server {
		return httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
			c.Add(1)
			w.WriteHeader(http.StatusForbidden)
			_, _ = w.Write([]byte(`{"code":11140,"msg":"request illegal"}`))
		}))
	}
	srv1 := mkBanned(&banned1)
	defer srv1.Close()
	srv2 := mkBanned(&banned2)
	defer srv2.Close()
	srv3 := mkBanned(&banned3)
	defer srv3.Close()
	srv4 := mkBanned(&banned4)
	defer srv4.Close()
	srv5 := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		healthy5.Add(1)
		w.WriteHeader(http.StatusOK)
		_, _ = w.Write([]byte(codebuddyCompletionJSON))
	}))
	defer srv5.Close()

	database, cleanup := setupChatTestDB(t)
	defer cleanup()
	if _, err := database.Exec(`DELETE FROM providerConnections`); err != nil {
		t.Fatalf("clear seeded connections: %v", err)
	}

	future := time.Now().UTC().Add(20 * 24 * time.Hour).Format(time.RFC3339)
	insertWithData := func(id string, prio int, data string) {
		if _, err := database.Exec(
			`INSERT INTO providerConnections (id, provider, authType, name, priority, isActive, data, createdAt, updatedAt) VALUES (?, 'codebuddy-intl', 'apikey', ?, ?, 1, ?, '2026-07-18T00:00:00Z', '2026-07-18T00:00:00Z')`,
			id, id, prio, data,
		); err != nil {
			t.Fatalf("insert %s: %v", id, err)
		}
	}
	insertWithData("cb-1", 1, `{"apiKey":"sk-1","baseUrl":"`+srv1.URL+`","bannedUntil":"`+future+`","banReason":"11140"}`)
	insertWithData("cb-2", 2, `{"apiKey":"sk-2","baseUrl":"`+srv2.URL+`","modelLock___all":"`+future+`","testStatus":"unavailable"}`)
	insertWithData("cb-3", 3, `{"apiKey":"sk-3","baseUrl":"`+srv3.URL+`","testStatus":"unavailable","lastError":{"status":403,"message":"Your account has been restricted due to unusual activity"}}`)
	insertWithData("cb-4", 4, `{"apiKey":"sk-4","baseUrl":"`+srv4.URL+`","bannedUntil":"`+future+`","rateLimitedUntil":"`+future+`"}`)
	insertWithData("cb-5", 5, `{"apiKey":"sk-5","baseUrl":"`+srv5.URL+`"}`)

	repo := db.NewRepo(database)
	if err := repo.SetProviderStrategy("codebuddy-intl", db.ProviderStrategy{
		RotateStrategy: "round-robin",
		StickyLimit:    1,
	}); err != nil {
		t.Fatalf("SetProviderStrategy: %v", err)
	}
	seedForceFallback(t, database)

	h := NewChatHandler(repo)
	body := []byte(`{"model":"claude-opus-4-6","messages":[{"role":"user","content":"hi"}]}`)
	for range 3 {
		rec := httptest.NewRecorder()
		if err := h.handleAccountFallback(context.Background(), rec, "codebuddy-intl", "claude-opus-4-6", "", body, false, false, "/v1/chat/completions"); err != nil {
			t.Fatalf("handleAccountFallback failed: %v", err)
		}
	}
	if banned1.Load()+banned2.Load()+banned3.Load()+banned4.Load() != 0 {
		t.Fatalf("banned accounts 1-4 were dialled (%d,%d,%d,%d), want all 0",
			banned1.Load(), banned2.Load(), banned3.Load(), banned4.Load())
	}
	if healthy5.Load() != 3 {
		t.Fatalf("healthy account 5 hit %d times, want 3", healthy5.Load())
	}

	// When every account is banned, forceFallback must still refuse rather than
	// dialing accounts 1-4.
	if _, err := database.Exec(`DELETE FROM providerConnections WHERE id = 'cb-5'`); err != nil {
		t.Fatalf("delete cb-5: %v", err)
	}
	rec := httptest.NewRecorder()
	if err := h.handleAccountFallback(context.Background(), rec, "codebuddy-intl", "claude-opus-4-6", "", body, false, false, "/v1/chat/completions"); err == nil {
		t.Fatal("expected error when all accounts are banned even with forceFallback=true")
	}
	if banned1.Load()+banned2.Load()+banned3.Load()+banned4.Load() != 0 {
		t.Fatalf("banned accounts 1-4 were dialled when all banned (%d,%d,%d,%d), want all 0",
			banned1.Load(), banned2.Load(), banned3.Load(), banned4.Load())
	}
}

// TestHandleAccountFallback_CodeBuddy400BanParksAccount verifies that a 11140
// ban returned on HTTP 400 (or wrapped in HTTP 200 JSON) still parks the
// account as banned and routes to the next account.
func TestHandleAccountFallback_CodeBuddy400BanParksAccount(t *testing.T) {
	var first, second atomic.Int32
	upstreamA := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		first.Add(1)
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusBadRequest)
		_, _ = w.Write([]byte(`{"code":11140,"msg":"request illegal","displayMsg":{"en":"Your account has been restricted due to unusual activity"}}`))
	}))
	defer upstreamA.Close()
	upstreamB := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		second.Add(1)
		w.WriteHeader(http.StatusOK)
		_, _ = w.Write([]byte(codebuddyCompletionJSON))
	}))
	defer upstreamB.Close()

	database, cleanup := setupChatTestDB(t)
	defer cleanup()
	if _, err := database.Exec(`DELETE FROM providerConnections`); err != nil {
		t.Fatalf("clear seeded connections: %v", err)
	}
	seedConnDB(t, database, "codebuddy-intl", "cb-400-a", "sk-a", upstreamA.URL)
	seedConnDB(t, database, "codebuddy-intl", "cb-400-b", "sk-b", upstreamB.URL)

	repo := db.NewRepo(database)
	h := NewChatHandler(repo)
	ctx := handlerutil.WithProbeContext(context.Background())
	body := []byte(`{"model":"claude-opus-4-6","messages":[{"role":"user","content":"hi"}]}`)

	if err := h.handleAccountFallback(ctx, httptest.NewRecorder(), "codebuddy-intl", "claude-opus-4-6", "", body, false, false, "/v1/chat/completions"); err != nil {
		t.Fatalf("handleAccountFallback: %v", err)
	}
	if first.Load() != 1 || second.Load() != 1 {
		t.Fatalf("hits = (%d, %d), want (1, 1)", first.Load(), second.Load())
	}
	var raw string
	if err := database.QueryRow(`SELECT data FROM providerConnections WHERE id = 'cb-400-a'`).Scan(&raw); err != nil {
		t.Fatalf("read connection data: %v", err)
	}
	if _, _, banned := db.ConnectionBannedUntil(raw); !banned {
		t.Errorf("400 11140 must record bannedUntil, got %s", raw)
	}
}
