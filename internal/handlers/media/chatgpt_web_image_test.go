package media

import (
	"encoding/base64"
	json "encoding/json/v2"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"panrouter/proxy/internal/db"
)

func TestHandleChatGptWebImage(t *testing.T) {
	var serverURL string
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch {
		case r.URL.Path == "/api/auth/session":
			_, _ = w.Write([]byte(`{"accessToken":"token-1"}`))
		case strings.HasPrefix(r.URL.Path, "/backend-api/sentinel/"):
			if strings.HasSuffix(r.URL.Path, "prepare") {
				_, _ = w.Write([]byte(`{"prepare_token":"prepare-1"}`))
			} else {
				_, _ = w.Write([]byte(`{"token":"requirements-1"}`))
			}
		case r.URL.Path == "/backend-api/f/conversation/prepare":
			_, _ = w.Write([]byte(`{"conduit_token":"conduit-1"}`))
		case r.URL.Path == "/backend-api/f/conversation":
			_, _ = w.Write([]byte(`{"conversation_id":"11111111-1111-1111-1111-111111111111","file-service://file-abc"}`))
		case r.URL.Path == "/backend-api/files/file-abc/download":
			_, _ = w.Write([]byte(`{"download_url":"` + serverURL + `/image.png"}`))
		case r.URL.Path == "/image.png":
			w.Header().Set("Content-Type", "image/png")
			_, _ = w.Write([]byte("PNGDATA"))
		default:
			http.NotFound(w, r)
		}
	}))
	defer upstream.Close()
	serverURL = upstream.URL

	database, cleanup := setupMultimodalTestDB(t)
	defer cleanup()
	connData, _ := json.Marshal(map[string]any{
		"apiKey":  "__Secure-next-auth.session-token=cookie",
		"baseUrl": upstream.URL,
	})
	if _, err := database.Exec(`INSERT INTO providerConnections (id, provider, authType, name, priority, isActive, data, createdAt, updatedAt) VALUES
		('conn-cg-1', 'chatgpt-web', 'cookie', 'ChatGPT Web Test', 1, 1, ?, '2026-07-18T00:00:00Z', '2026-07-18T00:00:00Z')`, string(connData)); err != nil {
		t.Fatalf("seed connection: %v", err)
	}
	h := newTestMediaHandler(db.NewRepo(database))

	body := `{"model":"chatgpt-web/gpt-image-2","prompt":"a red apple"}`
	rec := httptest.NewRecorder()
	req := httptest.NewRequest(http.MethodPost, "/v1/images/generations", strings.NewReader(body))
	req.Header.Set("Content-Type", "application/json")
	h.HandleImages(rec, req)

	if rec.Code != http.StatusOK {
		t.Fatalf("status = %d, body = %s", rec.Code, rec.Body.String())
	}
	var out struct {
		Data []struct {
			B64  string `json:"b64_json"`
			Mime string `json:"mime_type"`
		} `json:"data"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &out); err != nil {
		t.Fatalf("unmarshal: %v (%s)", err, rec.Body.String())
	}
	if len(out.Data) != 1 {
		t.Fatalf("data = %+v", out.Data)
	}
	decoded, _ := base64.StdEncoding.DecodeString(out.Data[0].B64)
	if string(decoded) != "PNGDATA" || out.Data[0].Mime != "image/png" {
		t.Errorf("image = %q, mime = %q", decoded, out.Data[0].Mime)
	}
}
