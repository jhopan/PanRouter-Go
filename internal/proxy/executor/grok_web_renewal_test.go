package executor

import (
	"context"
	json "encoding/json/v2"
	"testing"

	"panrouter/proxy/internal/browserlogin"
	"panrouter/proxy/internal/db"
	"panrouter/proxy/internal/models"
)

func TestGrokRenewalStoresTheNewCookie(t *testing.T) {
	sqldb, err := db.OpenDatabase(t.TempDir() + "/grok-renewal.sqlite")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = sqldb.Close() })
	if err := db.EnsureCoreSchema(sqldb); err != nil {
		t.Fatal(err)
	}
	repo := db.NewRepo(sqldb)
	conn := &models.ProviderConnection{ID: "conn-grok", Provider: "grok-web"}
	if err := repo.CreateProviderConnectionFull(conn.ID, conn.Provider, "cookie", "grok-test", nil, `{"apiKey":"sso=old","name":"kept"}`); err != nil {
		t.Fatal(err)
	}
	conn.Data = `{"apiKey":"sso=old","name":"kept"}`

	origConn := grokRenewalConn
	origOpen := grokRenewalOpen
	t.Cleanup(func() {
		grokRenewalConn = origConn
		grokRenewalOpen = origOpen
	})
	grokRenewalConn = func(*db.Repo, string) (*models.ProviderConnection, error) { return conn, nil }
	grokRenewalOpen = func(context.Context) (*browserlogin.Result, error) {
		return &browserlogin.Result{CookieHeader: "sso=new; sso-rw=rw-new"}, nil
	}

	outcome, err := RenewGrokCredential(context.Background(), repo, conn.ID)
	if err != nil {
		t.Fatalf("RenewGrokCredential: %v", err)
	}
	if !outcome.Renewed {
		t.Error("renewal reported nothing renewed")
	}
	stored, err := repo.GetProviderConnectionByID(conn.ID)
	if err != nil || stored == nil {
		t.Fatalf("read back: %v", err)
	}
	var raw map[string]any
	if err := json.Unmarshal([]byte(stored.Data), &raw); err != nil {
		t.Fatalf("stored data is not JSON: %v", err)
	}
	if raw["apiKey"] != "sso=new; sso-rw=rw-new" {
		t.Errorf("stored apiKey = %v, want the new cookie", raw["apiKey"])
	}
	if raw["name"] != "kept" {
		t.Errorf("name = %v, want it kept", raw["name"])
	}
}
