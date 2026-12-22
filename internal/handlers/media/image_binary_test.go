package media

import (
	json "encoding/json/v2"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"panrouter/proxy/internal/db"
)

func TestHandleImages_BinaryOutput(t *testing.T) {
	tests := []struct {
		name        string
		outputFmt   string
		wantMime    string
		wantFileExt string
	}{
		{name: "default png", outputFmt: "", wantMime: "image/png", wantFileExt: "image.png"},
		{name: "jpeg codec", outputFmt: "jpeg", wantMime: "image/jpeg", wantFileExt: "image.jpg"},
		{name: "webp codec", outputFmt: "webp", wantMime: "image/webp", wantFileExt: "image.webp"},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				w.Header().Set("Content-Type", "application/json")
				w.WriteHeader(http.StatusOK)
				_, _ = w.Write([]byte(`{"created":1,"data":[{"b64_json":"aGVsbG8="}]}`))
			}))
			defer upstream.Close()

			database, cleanup := setupMultimodalTestDB(t)
			defer cleanup()
			seedOpenAIConn(t, database, upstream.URL)

			handler := newTestMediaHandler(db.NewRepo(database))
			body := map[string]any{
				"model":  "openai/dall-e-3",
				"prompt": "a cat",
			}
			if tc.outputFmt != "" {
				body["output_format"] = tc.outputFmt
			}
			encoded, _ := json.Marshal(body)
			req := httptest.NewRequest("POST", "/v1/images/generations?response_format=binary", strings.NewReader(string(encoded)))
			req.Header.Set("Content-Type", "application/json")
			rec := httptest.NewRecorder()

			handler.HandleImages(rec, req)

			if rec.Code != http.StatusOK {
				t.Fatalf("expected 200, got %d: %s", rec.Code, rec.Body.String())
			}
			if got := rec.Header().Get("Content-Type"); got != tc.wantMime {
				t.Errorf("Content-Type = %q, want %q", got, tc.wantMime)
			}
			if got := rec.Header().Get("Content-Disposition"); !strings.Contains(got, tc.wantFileExt) {
				t.Errorf("Content-Disposition = %q, want %q", got, tc.wantFileExt)
			}
			if got := rec.Body.String(); got != "hello" {
				t.Errorf("body = %q, want decoded image bytes", got)
			}
		})
	}
}
