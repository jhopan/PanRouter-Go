package dashboard

import (
	json "encoding/json/v2"
	"net/http"
	"net/http/httptest"
	"testing"
)

func TestHandleBrowserStatusReportsAvailability(t *testing.T) {
	rec := httptest.NewRecorder()
	(&DashboardHandler{}).HandleBrowserStatus(rec, httptest.NewRequest(http.MethodGet, "/api/providers/browser-status", nil))
	if rec.Code != http.StatusOK {
		t.Fatalf("status = %d, want 200", rec.Code)
	}
	var out struct {
		Available bool   `json:"available"`
		Path      string `json:"path"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &out); err != nil {
		t.Fatalf("unmarshal: %v", err)
	}
	if out.Available && out.Path == "" {
		t.Error("available=true with an empty path")
	}
	if !out.Available && out.Path != "" {
		t.Errorf("available=false but path=%q", out.Path)
	}
}
