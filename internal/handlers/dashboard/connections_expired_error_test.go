package dashboard

import (
	json "encoding/json/v2"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"
)

func TestHandleGetConnections_ClearsExpiredQuotaError(t *testing.T) {
	repo, cleanup := setupTestDB(t)
	defer cleanup()
	router := setupTestRouter(repo)

	past := time.Now().UTC().Add(-time.Hour).Format(time.RFC3339)
	data := `{"apiKey":"sk-agnes-test","quotaExhaustedUntil":"` + past + `","rateLimitedUntil":"` + past +
		`","lastError":{"message":"Quota exhausted — resets ` + past + `"},"errorCode":429,` +
		`"testStatus":"unavailable","status":"error","backoffLevel":2}`
	if err := repo.CreateProviderConnectionFull("conn-agnes-expired", "agnes", "apikey", "Agnes", nil, data); err != nil {
		t.Fatalf("create connection: %v", err)
	}

	req := httptest.NewRequest(http.MethodGet, "/api/connections", nil)
	rec := httptest.NewRecorder()
	router.ServeHTTP(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("GET /api/connections = %d: %s", rec.Code, rec.Body.String())
	}

	var listed []map[string]any
	if err := json.Unmarshal(rec.Body.Bytes(), &listed); err != nil {
		t.Fatalf("decode connections: %v", err)
	}
	var got map[string]any
	for _, c := range listed {
		if c["id"] == "conn-agnes-expired" {
			got = c
			break
		}
	}
	if got == nil {
		t.Fatalf("connection missing from response: %s", rec.Body.String())
	}
	if got["lastError"] != nil {
		t.Errorf("lastError = %v, want nil", got["lastError"])
	}
	if got["testStatus"] != "active" {
		t.Errorf("testStatus = %v, want active", got["testStatus"])
	}
	if got["errorCode"] != nil {
		t.Errorf("errorCode = %v, want nil", got["errorCode"])
	}
}
