package chat

import (
	"database/sql"
	"net/http"
	"net/http/httptest"
	"testing"

	"panrouter/proxy/internal/db"
	"panrouter/proxy/internal/proxy"
)

func newAuthRelayPool(t *testing.T, database *sql.DB, relayURL, token string, strict bool) string {
	t.Helper()
	if _, err := database.Exec(`CREATE TABLE IF NOT EXISTS proxyPools (
		id TEXT PRIMARY KEY,
		isActive INTEGER DEFAULT 1,
		testStatus TEXT,
		data TEXT NOT NULL,
		createdAt TEXT NOT NULL,
		updatedAt TEXT NOT NULL
	)`); err != nil {
		t.Fatalf("create proxyPools: %v", err)
	}
	repo := db.NewRepo(database)
	created, err := repo.InsertProxyPool(db.ProxyPoolData{
		Name: "relay-auth", ProxyURL: relayURL, Type: "vercel", StrictProxy: strict, RelayToken: token,
	})
	if err != nil {
		t.Fatalf("insert pool: %v", err)
	}
	return created["id"].(string)
}

func TestRelayClient_SendsPoolTokenAndHonorsStrictProxy(t *testing.T) {
	database, cleanup := setupChatTestDB(t)
	defer cleanup()

	var gotAuth string
	relay := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		gotAuth = r.Header.Get("x-relay-auth")
		w.WriteHeader(http.StatusOK)
	}))
	defer relay.Close()

	poolID := newAuthRelayPool(t, database, relay.URL, "pool-secret-token", true)
	h := &ChatHandler{Repo: db.NewRepo(database), Client: &http.Client{}}
	client, err := h.getClientForConnection(&ConnectionData{ProxyPoolID: poolID})
	if err != nil {
		t.Fatalf("getClientForConnection: %v", err)
	}
	if !proxy.ForbidsDirectReplay(client) {
		t.Fatal("strict relay pool client is missing the no-direct-replay marker")
	}
	req, _ := http.NewRequest(http.MethodPost, "https://api.agnes.test/v1/chat", nil)
	resp, err := client.Do(req)
	if err != nil {
		t.Fatalf("relay request: %v", err)
	}
	_ = resp.Body.Close()
	if gotAuth != "pool-secret-token" {
		t.Errorf("x-relay-auth = %q, want pool-secret-token", gotAuth)
	}
}

func TestRelayClient_NoTokenLeavesHeaderAbsent(t *testing.T) {
	database, cleanup := setupChatTestDB(t)
	defer cleanup()

	var gotAuth string
	relay := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		gotAuth = r.Header.Get("x-relay-auth")
		w.WriteHeader(http.StatusOK)
	}))
	defer relay.Close()

	poolID := newAuthRelayPool(t, database, relay.URL, "", true)
	h := &ChatHandler{Repo: db.NewRepo(database), Client: &http.Client{}}
	client, err := h.getClientForConnection(&ConnectionData{ProxyPoolID: poolID})
	if err != nil {
		t.Fatalf("getClientForConnection: %v", err)
	}
	req, _ := http.NewRequest(http.MethodPost, "https://api.agnes.test/v1/chat", nil)
	resp, err := client.Do(req)
	if err != nil {
		t.Fatalf("relay request: %v", err)
	}
	_ = resp.Body.Close()
	if gotAuth != "" {
		t.Errorf("x-relay-auth = %q, want empty", gotAuth)
	}
}

func TestHTTPProxyPool_SendsTokenOnConnect(t *testing.T) {
	database, cleanup := setupChatTestDB(t)
	defer cleanup()
	if _, err := database.Exec(`CREATE TABLE IF NOT EXISTS proxyPools (
		id TEXT PRIMARY KEY,
		isActive INTEGER DEFAULT 1,
		testStatus TEXT,
		data TEXT NOT NULL,
		createdAt TEXT NOT NULL,
		updatedAt TEXT NOT NULL
	)`); err != nil {
		t.Fatalf("create proxyPools: %v", err)
	}

	var gotAuth string
	proxySrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method == http.MethodConnect {
			gotAuth = r.Header.Get("x-relay-auth")
		}
		w.WriteHeader(http.StatusForbidden)
	}))
	defer proxySrv.Close()

	repo := db.NewRepo(database)
	created, err := repo.InsertProxyPool(db.ProxyPoolData{
		Name: "warp-http", ProxyURL: proxySrv.URL, Type: "http", StrictProxy: true, RelayToken: "connect-secret",
	})
	if err != nil {
		t.Fatalf("insert pool: %v", err)
	}
	h := &ChatHandler{Repo: repo, Client: &http.Client{}}
	client, err := h.getClientForConnection(&ConnectionData{ProxyPoolID: created["id"].(string)})
	if err != nil {
		t.Fatalf("getClientForConnection: %v", err)
	}
	if !proxy.ForbidsDirectReplay(client) {
		t.Fatal("strict HTTP proxy client is missing the no-direct-replay marker")
	}
	req, _ := http.NewRequest(http.MethodPost, "https://api.agnes.test/v1/chat", nil)
	resp, err := client.Do(req)
	if resp != nil {
		_ = resp.Body.Close()
	}
	if err == nil {
		t.Fatal("expected the refused CONNECT to surface as an error")
	}
	if gotAuth != "connect-secret" {
		t.Errorf("CONNECT x-relay-auth = %q, want connect-secret", gotAuth)
	}
}

func TestRelayClient_IsolatesTokenPerPool(t *testing.T) {
	database, cleanup := setupChatTestDB(t)
	defer cleanup()

	var gotA, gotB string
	relayA := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		gotA = r.Header.Get("x-relay-auth")
		w.WriteHeader(http.StatusOK)
	}))
	defer relayA.Close()
	relayB := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		gotB = r.Header.Get("x-relay-auth")
		w.WriteHeader(http.StatusOK)
	}))
	defer relayB.Close()

	poolA := newAuthRelayPool(t, database, relayA.URL, "token-pool-a", true)
	poolB := newAuthRelayPool(t, database, relayB.URL, "", true)
	h := &ChatHandler{Repo: db.NewRepo(database), Client: &http.Client{}}

	cA, err := h.getClientForConnection(&ConnectionData{ProxyPoolID: poolA})
	if err != nil {
		t.Fatalf("poolA client: %v", err)
	}
	cB, err := h.getClientForConnection(&ConnectionData{ProxyPoolID: poolB})
	if err != nil {
		t.Fatalf("poolB client: %v", err)
	}

	reqA, _ := http.NewRequest(http.MethodPost, "https://api.agnes.test/v1/chat", nil)
	if resp, err := cA.Do(reqA); err != nil {
		t.Fatalf("poolA do: %v", err)
	} else {
		_ = resp.Body.Close()
	}
	reqB, _ := http.NewRequest(http.MethodPost, "https://api.agnes.test/v1/chat", nil)
	if resp, err := cB.Do(reqB); err != nil {
		t.Fatalf("poolB do: %v", err)
	} else {
		_ = resp.Body.Close()
	}
	if gotA != "token-pool-a" {
		t.Errorf("poolA x-relay-auth = %q, want token-pool-a", gotA)
	}
	if gotB != "" {
		t.Errorf("poolB leaked x-relay-auth = %q, want empty", gotB)
	}
}
