package executor

import (
	"context"
	"encoding/base64"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	json "encoding/json/v2"

	"panrouter/proxy/internal/providers"
)

func chatGptWebTestServer(t *testing.T, seen *[]string) *httptest.Server {
	t.Helper()
	return httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		*seen = append(*seen, r.Method+" "+r.URL.Path+" "+r.Header.Get(chatGptWebRequirementsHeader))
		switch {
		case r.URL.Path == "/api/auth/session":
			_, _ = w.Write([]byte(`{"accessToken":"token-1"}`))
		case r.URL.Path == "/backend-api/sentinel/chat-requirements/prepare":
			if r.Header.Get(chatGptWebPrepareHeader) == "" {
				t.Errorf("prepare token header missing")
			}
			_, _ = w.Write([]byte(`{"prepare_token":"prepare-1"}`))
		case r.URL.Path == "/backend-api/sentinel/chat-requirements":
			if r.Header.Get(chatGptWebPrepareHeader) != "prepare-1" {
				t.Errorf("requirements prepare header = %q", r.Header.Get(chatGptWebPrepareHeader))
			}
			_, _ = w.Write([]byte(`{"token":"requirements-1"}`))
		case r.URL.Path == "/backend-api/f/conversation/prepare":
			if r.Header.Get("X-Conduit-Token") != "" {
				t.Errorf("unexpected conduit on prepare")
			}
			_, _ = w.Write([]byte(`{"conduit_token":"conduit-1"}`))
		case r.URL.Path == "/backend-api/f/conversation":
			if r.Header.Get("X-Conduit-Token") != "conduit-1" {
				t.Errorf("conduit = %q", r.Header.Get("X-Conduit-Token"))
			}
			w.Header().Set("Content-Type", "text/event-stream")
			_, _ = w.Write([]byte("data: {\"conversation_id\":\"11111111-1111-1111-1111-111111111111\"}\n\n"))
		case strings.HasPrefix(r.URL.Path, "/backend-api/conversation/"):
			_, _ = w.Write([]byte(`{"mapping":{"n":{"message":{"author":{"role":"assistant"},"content":{"content_type":"text","parts":["hello from chatgpt web"]},"metadata":{"is_complete":true}}}}}`))
		default:
			http.NotFound(w, r)
		}
	}))
}

func TestForwardChatGptWeb(t *testing.T) {
	seen := []string{}
	srv := chatGptWebTestServer(t, &seen)
	defer srv.Close()

	body := []byte(`{"model":"gpt-5-6","messages":[{"role":"user","content":"hi"}]}`)
	rec := httptest.NewRecorder()
	req := &Request{
		Ctx:    context.Background(),
		Client: srv.Client(),
		Config: &providers.ProviderConfig{BaseURL: srv.URL},
		APIKey: "__Secure-next-auth.session-token=abc",
		Body:   body,
	}
	if err := ForwardChatGptWeb(rec, req); err != nil {
		t.Fatalf("ForwardChatGptWeb: %v", err)
	}
	if rec.Code != http.StatusOK {
		t.Fatalf("status = %d, body = %s", rec.Code, rec.Body.String())
	}
	var out struct {
		Choices []struct {
			Message struct {
				Content string `json:"content"`
			} `json:"message"`
		} `json:"choices"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &out); err != nil {
		t.Fatalf("unmarshal: %v (%s)", err, rec.Body.String())
	}
	if len(out.Choices) != 1 || out.Choices[0].Message.Content != "hello from chatgpt web" {
		t.Fatalf("choices = %+v", out.Choices)
	}
	foundRequirements := false
	for _, call := range seen {
		if strings.Contains(call, "requirements-1") {
			foundRequirements = true
		}
	}
	if !foundRequirements {
		t.Errorf("sentinel requirements header was not sent: %v", seen)
	}
}

func TestGenerateChatGptWebImage(t *testing.T) {
	var serverURL string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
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
	defer srv.Close()
	serverURL = srv.URL

	results, err := GenerateChatGptWebImage(context.Background(), srv.Client(), &providers.ProviderConfig{BaseURL: srv.URL}, "__Secure-next-auth.session-token=abc", "a red apple", "1024x1024", 1)
	if err != nil {
		t.Fatalf("GenerateChatGptWebImage: %v", err)
	}
	if len(results) != 1 {
		t.Fatalf("results = %d, want 1", len(results))
	}
	data, _ := base64.StdEncoding.DecodeString(results[0].B64)
	if string(data) != "PNGDATA" || results[0].Mime != "image/png" {
		t.Errorf("image = %q, mime = %q", data, results[0].Mime)
	}
}

func TestChatGptWebCookieHeader(t *testing.T) {
	tests := []struct {
		name string
		raw  string
		want string
	}{
		{
			name: "empty",
			raw:  "   ",
			want: "",
		},
		{
			name: "bare token",
			raw:  "token-value",
			want: "__Secure-next-auth.session-token=token-value",
		},
		{
			name: "cookie header with prefix",
			raw:  "Cookie: __Secure-next-auth.session-token=abc; oai-did=123",
			want: "__Secure-next-auth.session-token=abc; oai-did=123",
		},
		{
			name: "Cookie-Editor JSON array export",
			raw: `[
				{"domain": "chatgpt.com", "name": "__Secure-next-auth.session-token", "value": "sess-1", "httpOnly": true},
				{"domain": ".chatgpt.com", "name": "oai-did", "value": "did-1"}
			]`,
			want: "__Secure-next-auth.session-token=sess-1; oai-did=did-1",
		},
		{
			name: "Playwright storage state",
			raw:  `{"cookies":[{"name":"__Secure-next-auth.session-token","value":"pw-1"},{"name":"oai-did","value":"did-2"}]}`,
			want: "__Secure-next-auth.session-token=pw-1; oai-did=did-2",
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got := ChatGptWebCookieHeader(tt.raw)
			if got != tt.want {
				t.Fatalf("ChatGptWebCookieHeader() = %q, want %q", got, tt.want)
			}
			if strings.ContainsAny(got, "\r\n") {
				t.Fatalf("expanded cookie header still carries newlines: %q", got)
			}
		})
	}
}
