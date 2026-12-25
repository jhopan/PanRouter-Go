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

func geminiWebMediaImageFixture(imageURL string) string {
	candidate := make([]any, 13)
	candidate[0] = "rc_image"
	candidate[1] = []any{"Generated image"}
	candidate[8] = []any{float64(2)}
	candidate[12] = []any{[]any{
		nil, nil, nil, nil, nil, nil, nil,
		[]any{[]any{[]any{[]any{nil, nil, nil, imageURL}}}},
	}}
	payload := make([]any, 5)
	payload[1] = []any{"c_image", "r_image"}
	payload[4] = []any{candidate}
	payload = append(payload, map[string]any{"40": "cf41b0e0dd7d53e5"})
	encoded, _ := json.Marshal(payload)
	envelope, _ := json.Marshal([]any{[]any{"wrb.fr", nil, string(encoded)}})
	return ")]}'\n\n177\n" + string(envelope) + "\n" + `[["e",11,null,null,22118]]` + "\n"
}

func TestHandleGeminiWebImage(t *testing.T) {
	var serverURL string
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch {
		case r.URL.Path == "/app":
			_, _ = w.Write([]byte(`<html><script>window.WIZ_global_data = {"cfb2h":"boq_test","FdrFJe":"123456"}</script></html>`))
		case strings.Contains(r.URL.Path, "StreamGenerate"):
			w.Header().Set("Content-Type", "text/plain; charset=utf-8")
			_, _ = w.Write([]byte(geminiWebMediaImageFixture(serverURL + "/image.png")))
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
		"apiKey":  "__Secure-1PSID=cookie",
		"baseUrl": upstream.URL,
	})
	if _, err := database.Exec(`INSERT INTO providerConnections (id, provider, authType, name, priority, isActive, data, createdAt, updatedAt) VALUES
		('conn-gweb-1', 'gemini-web', 'cookie', 'Gemini Web Test', 1, 1, ?, '2026-07-18T00:00:00Z', '2026-07-18T00:00:00Z')`, string(connData)); err != nil {
		t.Fatalf("seed connection: %v", err)
	}
	h := newTestMediaHandler(db.NewRepo(database))

	body := `{"model":"gemini-web/gemini-image","prompt":"a red apple"}`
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
	if string(decoded) != "PNGDATA" {
		t.Errorf("image = %q, want PNGDATA", decoded)
	}
	if out.Data[0].Mime != "image/png" {
		t.Errorf("mime = %q", out.Data[0].Mime)
	}
}
