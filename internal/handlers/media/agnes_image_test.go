package media

import (
	json "encoding/json/v2"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"panrouter/proxy/internal/db"
)

func TestHandleImages_AgnesNormalizesPayload(t *testing.T) {
	var got map[string]any
	var gotPath string
	var gotAuth string
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		gotPath = r.URL.Path
		gotAuth = r.Header.Get("Authorization")
		raw, _ := io.ReadAll(r.Body)
		_ = json.Unmarshal(raw, &got)
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"created":1,"data":[{"url":"https://example.com/a.png"}]}`))
	}))
	defer upstream.Close()

	database, cleanup := setupMultimodalTestDB(t)
	defer cleanup()
	data, _ := json.Marshal(map[string]any{"apiKey": "sk-agnes", "baseUrl": upstream.URL})
	if _, err := database.Exec(`INSERT INTO providerConnections (id, provider, authType, name, priority, isActive, data, createdAt, updatedAt) VALUES
		('conn-agnes-img', 'agnes', 'apikey', 'Agnes Test', 1, 1, ?, '2026-12-31T00:00:00Z', '2026-12-31T00:00:00Z')`, string(data)); err != nil {
		t.Fatalf("seed agnes connection: %v", err)
	}

	handler := newTestMediaHandler(db.NewRepo(database))
	body := `{"model":"agnes/agnes-image-2.5-flash","prompt":"a cat","image":"https://example.com/in.png","response_format":"b64_json"}`
	req := httptest.NewRequest("POST", "/v1/images/generations", strings.NewReader(body))
	req.Header.Set("Content-Type", "application/json")
	rec := httptest.NewRecorder()

	handler.HandleImages(rec, req)

	if rec.Code != http.StatusOK {
		t.Fatalf("status = %d, want 200: %s", rec.Code, rec.Body.String())
	}
	if gotPath != "/v1/images/generations" {
		t.Errorf("path = %q, want /v1/images/generations", gotPath)
	}
	if gotAuth != "Bearer sk-agnes" {
		t.Errorf("Authorization = %q, want Bearer sk-agnes", gotAuth)
	}
	if got["model"] != "agnes-image-2.5-flash" || got["prompt"] != "a cat" || got["size"] != "1K" {
		t.Errorf("model/prompt/size = %v/%v/%v, want agnes-image-2.5-flash/a cat/1K", got["model"], got["prompt"], got["size"])
	}
	if _, exists := got["response_format"]; exists {
		t.Error("response_format must be moved into extra_body")
	}
	if got["return_base64"] != true {
		t.Errorf("return_base64 = %v, want true for b64_json", got["return_base64"])
	}
	extra, ok := got["extra_body"].(map[string]any)
	if !ok {
		t.Fatalf("extra_body = %v", got["extra_body"])
	}
	if extra["response_format"] != "b64_json" {
		t.Errorf("extra_body.response_format = %v", extra["response_format"])
	}
	if imgs, ok := extra["image"].([]any); !ok || len(imgs) != 1 || imgs[0] != "https://example.com/in.png" {
		t.Errorf("extra_body.image = %v", extra["image"])
	}
}

func TestHandleImages_AgnesAutoSizeUsesDefault(t *testing.T) {
	var got map[string]any
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		raw, _ := io.ReadAll(r.Body)
		_ = json.Unmarshal(raw, &got)
		w.Header().Set("Content-Type", "application/json")
		_, _ = io.WriteString(w, `{"data":[{"url":"https://example.com/out.png"}]}`)
	}))
	defer upstream.Close()

	database, cleanup := setupMultimodalTestDB(t)
	defer cleanup()
	data, _ := json.Marshal(map[string]any{"apiKey": "sk-agnes", "baseUrl": upstream.URL})
	if _, err := database.Exec(`INSERT INTO providerConnections (id, provider, authType, name, priority, isActive, data, createdAt, updatedAt) VALUES
		('conn-agnes-auto', 'agnes', 'apikey', 'Agnes Test', 1, 1, ?, '2026-12-31T00:00:00Z', '2026-12-31T00:00:00Z')`, string(data)); err != nil {
		t.Fatalf("seed agnes connection: %v", err)
	}

	handler := newTestMediaHandler(db.NewRepo(database))
	req := httptest.NewRequest("POST", "/v1/images/generations", strings.NewReader(`{"model":"agnes/agnes-image-2.5-flash","prompt":"a cat","size":"auto"}`))
	req.Header.Set("Content-Type", "application/json")
	rec := httptest.NewRecorder()
	handler.HandleImages(rec, req)

	if rec.Code != http.StatusOK {
		t.Fatalf("status = %d, want 200: %s", rec.Code, rec.Body.String())
	}
	if got["size"] != "1K" {
		t.Errorf("size = %v, want 1K", got["size"])
	}
}

func TestHandleImages_AgnesDefaultsSizeFor20(t *testing.T) {
	var got map[string]any
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		raw, _ := io.ReadAll(r.Body)
		_ = json.Unmarshal(raw, &got)
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"data":[{"url":"https://example.com/a.png"}]}`))
	}))
	defer upstream.Close()

	database, cleanup := setupMultimodalTestDB(t)
	defer cleanup()
	data, _ := json.Marshal(map[string]any{"apiKey": "sk-agnes", "baseUrl": upstream.URL})
	if _, err := database.Exec(`INSERT INTO providerConnections (id, provider, authType, name, priority, isActive, data, createdAt, updatedAt) VALUES
		('conn-agnes-img20', 'agnes', 'apikey', 'Agnes Test', 1, 1, ?, '2026-12-31T00:00:00Z', '2026-12-31T00:00:00Z')`, string(data)); err != nil {
		t.Fatalf("seed agnes connection: %v", err)
	}

	handler := newTestMediaHandler(db.NewRepo(database))
	req := httptest.NewRequest("POST", "/v1/images/generations", strings.NewReader(`{"model":"agnes/agnes-image-2.0-flash","prompt":"a cat"}`))
	req.Header.Set("Content-Type", "application/json")
	rec := httptest.NewRecorder()
	handler.HandleImages(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("status = %d, want 200: %s", rec.Code, rec.Body.String())
	}
	if got["size"] != "1024x1024" {
		t.Errorf("size = %v, want 1024x1024", got["size"])
	}
}

func TestHandleImages_AgnesMissingPromptIs400(t *testing.T) {
	database, cleanup := setupMultimodalTestDB(t)
	defer cleanup()
	handler := newTestMediaHandler(db.NewRepo(database))
	req := httptest.NewRequest("POST", "/v1/images/generations", strings.NewReader(`{"model":"agnes/agnes-image-2.5-flash"}`))
	req.Header.Set("Content-Type", "application/json")
	rec := httptest.NewRecorder()
	handler.HandleImages(rec, req)
	if rec.Code != http.StatusBadRequest {
		t.Fatalf("status = %d, want 400: %s", rec.Code, rec.Body.String())
	}
}
