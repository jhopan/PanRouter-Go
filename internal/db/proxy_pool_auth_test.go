package db

import (
	"strings"
	"testing"

	"panrouter/proxy/internal/vault"
)

func TestProxyPoolRelayTokenSealedAndRedacted(t *testing.T) {
	database, cleanup := setupTestDB(t)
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
	v, err := vault.New([]byte("01234567890123456789012345678901"))
	if err != nil {
		t.Fatalf("build vault: %v", err)
	}
	repo := NewRepo(database)
	repo.SetVault(v)

	created, err := repo.InsertProxyPool(ProxyPoolData{
		Name: "warp-relay", ProxyURL: "http://100.109.183.101:3101", Type: "http", StrictProxy: true,
		RelayToken: "relay-secret-token-123",
	})
	if err != nil {
		t.Fatalf("InsertProxyPool: %v", err)
	}
	id := created["id"].(string)
	if _, ok := created["relayToken"]; ok {
		t.Fatal("create response exposed relayToken")
	}
	if created["hasRelayToken"] != true {
		t.Fatalf("create hasRelayToken = %v, want true", created["hasRelayToken"])
	}

	var rawData, wrapped, ciphertext string
	if err := database.QueryRow(`SELECT data, relayTokenWrappedDEK, relayTokenCiphertext FROM proxyPools WHERE id = ?`, id).
		Scan(&rawData, &wrapped, &ciphertext); err != nil {
		t.Fatalf("read pool row: %v", err)
	}
	if strings.Contains(rawData, "relay-secret-token-123") {
		t.Errorf("raw pool data holds the plaintext token: %s", rawData)
	}
	if wrapped == "" || ciphertext == "" {
		t.Fatalf("sealed columns empty: wrapped=%q ciphertext=%q", wrapped, ciphertext)
	}

	pool, err := repo.GetProxyPool(id)
	if err != nil {
		t.Fatalf("GetProxyPool: %v", err)
	}
	if pool.RelayToken != "relay-secret-token-123" {
		t.Errorf("RelayToken = %q, want relay-secret-token-123", pool.RelayToken)
	}

	pools, err := repo.ListProxyPools()
	if err != nil || len(pools) != 1 {
		t.Fatalf("ListProxyPools: pools=%v err=%v", pools, err)
	}
	if _, ok := pools[0]["relayToken"]; ok {
		t.Error("list response exposed relayToken")
	}
	if pools[0]["hasRelayToken"] != true {
		t.Errorf("list hasRelayToken = %v, want true", pools[0]["hasRelayToken"])
	}

	if err := repo.UpdateProxyPool(id, map[string]any{"clearRelayToken": true}); err != nil {
		t.Fatalf("clear relay token: %v", err)
	}
	pool, err = repo.GetProxyPool(id)
	if err != nil {
		t.Fatalf("GetProxyPool after clear: %v", err)
	}
	if pool.RelayToken != "" {
		t.Errorf("RelayToken after clear = %q, want empty", pool.RelayToken)
	}
	pools, _ = repo.ListProxyPools()
	if pools[0]["hasRelayToken"] != false {
		t.Errorf("hasRelayToken after clear = %v, want false", pools[0]["hasRelayToken"])
	}
}

func TestProxyPoolRelayTokenNoVaultRedactedFromList(t *testing.T) {
	database, cleanup := setupTestDB(t)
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
	repo := NewRepo(database)
	created, err := repo.InsertProxyPool(ProxyPoolData{
		Name: "no-vault", ProxyURL: "http://relay.test", Type: "http", RelayToken: "plain-token",
	})
	if err != nil {
		t.Fatalf("InsertProxyPool: %v", err)
	}
	pools, err := repo.ListProxyPools()
	if err != nil || len(pools) != 1 {
		t.Fatalf("ListProxyPools: %v %v", pools, err)
	}
	if _, ok := pools[0]["relayToken"]; ok {
		t.Fatal("list response exposed relayToken")
	}
	if pools[0]["hasRelayToken"] != true {
		t.Fatalf("hasRelayToken = %v, want true", pools[0]["hasRelayToken"])
	}
	pool, err := repo.GetProxyPool(created["id"].(string))
	if err != nil || pool.RelayToken != "plain-token" {
		t.Fatalf("GetProxyPool token = %q err=%v", pool.RelayToken, err)
	}
}
