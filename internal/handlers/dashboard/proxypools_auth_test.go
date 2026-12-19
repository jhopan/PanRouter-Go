package dashboard

import (
	"bytes"
	json "encoding/json/v2"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

func TestProxyPoolRelayTokenAPI_RedactsAndSendsToRelay(t *testing.T) {
	repo, cleanup := setupTestDB(t)
	defer cleanup()
	if _, err := repo.RawDB().Exec(`CREATE TABLE IF NOT EXISTS proxyPools (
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
	relay := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		gotAuth = r.Header.Get("x-relay-auth")
		w.WriteHeader(http.StatusOK)
	}))
	defer relay.Close()

	router := setupTestRouter(repo)
	createBody, _ := json.Marshal(map[string]any{
		"name": "warp", "proxyUrl": relay.URL, "type": "vercel", "strictProxy": true,
		"relayToken": "super-secret-relay-token",
	})
	req := httptest.NewRequest(http.MethodPost, "/api/proxy-pools", bytes.NewReader(createBody))
	req.Header.Set("Content-Type", "application/json")
	rec := httptest.NewRecorder()
	router.ServeHTTP(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("create status = %d: %s", rec.Code, rec.Body.String())
	}
	if strings.Contains(rec.Body.String(), "super-secret-relay-token") {
		t.Fatal("create response leaked relayToken")
	}
	var created map[string]any
	_ = json.Unmarshal(rec.Body.Bytes(), &created)
	if created["hasRelayToken"] != true {
		t.Fatalf("create hasRelayToken = %v, want true", created["hasRelayToken"])
	}
	poolID, _ := created["id"].(string)

	req = httptest.NewRequest(http.MethodGet, "/api/proxy-pools", nil)
	listRec := httptest.NewRecorder()
	router.ServeHTTP(listRec, req)
	if strings.Contains(listRec.Body.String(), "super-secret-relay-token") {
		t.Fatal("list response leaked relayToken")
	}
	if !strings.Contains(listRec.Body.String(), `"hasRelayToken":true`) {
		t.Fatalf("list response missing hasRelayToken: %s", listRec.Body.String())
	}

	req = httptest.NewRequest(http.MethodPost, "/api/proxy-pools/"+poolID+"/test", nil)
	testRec := httptest.NewRecorder()
	router.ServeHTTP(testRec, req)
	if testRec.Code != http.StatusOK {
		t.Fatalf("test status = %d: %s", testRec.Code, testRec.Body.String())
	}
	if gotAuth != "super-secret-relay-token" {
		t.Errorf("relay x-relay-auth = %q, want super-secret-relay-token", gotAuth)
	}

	// Update token, verify still redacted, then clear and verify header stops.
	updBody, _ := json.Marshal(map[string]any{"relayToken": "rotated-secret"})
	req = httptest.NewRequest(http.MethodPut, "/api/proxy-pools/"+poolID, bytes.NewReader(updBody))
	req.Header.Set("Content-Type", "application/json")
	updRec := httptest.NewRecorder()
	router.ServeHTTP(updRec, req)
	if updRec.Code != http.StatusOK {
		t.Fatalf("update status = %d: %s", updRec.Code, updRec.Body.String())
	}
	if strings.Contains(updRec.Body.String(), "rotated-secret") {
		t.Fatal("update response leaked relayToken")
	}
	gotAuth = ""
	req = httptest.NewRequest(http.MethodPost, "/api/proxy-pools/"+poolID+"/test", nil)
	router.ServeHTTP(httptest.NewRecorder(), req)
	if gotAuth != "rotated-secret" {
		t.Errorf("relay x-relay-auth after rotate = %q, want rotated-secret", gotAuth)
	}

	clearBody, _ := json.Marshal(map[string]any{"clearRelayToken": true})
	req = httptest.NewRequest(http.MethodPut, "/api/proxy-pools/"+poolID, bytes.NewReader(clearBody))
	req.Header.Set("Content-Type", "application/json")
	router.ServeHTTP(httptest.NewRecorder(), req)
	gotAuth = "stale"
	req = httptest.NewRequest(http.MethodPost, "/api/proxy-pools/"+poolID+"/test", nil)
	router.ServeHTTP(httptest.NewRecorder(), req)
	if gotAuth != "" {
		t.Errorf("relay x-relay-auth after clear = %q, want empty", gotAuth)
	}
}
