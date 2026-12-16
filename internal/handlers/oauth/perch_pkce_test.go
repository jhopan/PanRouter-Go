package oauth

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

func TestPerchAuthorizeOffersGoogleAndGitHub(t *testing.T) {
	handler := NewOAuthHandler(nil)
	for _, login := range []string{"google", "github"} {
		req := httptest.NewRequest(http.MethodGet,
			"/api/oauth/pkce/authorize?provider=perch&login="+login+"&redirect_uri="+
				"http%3A%2F%2Flocalhost%3A20130%2Fcallback", nil)
		rec := httptest.NewRecorder()
		handler.HandlePKCEAuthorize(rec, req)
		if rec.Code != http.StatusOK {
			t.Fatalf("%s: expected 200, got %d: %s", login, rec.Code, rec.Body.String())
		}
		body := rec.Body.String()
		for _, want := range []string{
			"/api/perch-terminal/cli-auth/start",
			"provider=" + login,
			"redirect_to=http%3A%2F%2Flocalhost%3A20130%2Fcallback",
			"code_challenge=",
			"code_challenge_method=s256",
			`"codeVerifier":`,
		} {
			if !strings.Contains(body, want) {
				t.Errorf("%s: response missing %q: %s", login, want, body)
			}
		}
	}

	bad := httptest.NewRequest(http.MethodGet, "/api/oauth/pkce/authorize?provider=perch&login=twitter", nil)
	rec := httptest.NewRecorder()
	handler.HandlePKCEAuthorize(rec, bad)
	if rec.Code != http.StatusBadRequest {
		t.Errorf("unsupported login: expected 400, got %d", rec.Code)
	}
}

func TestPerchExchangeUsesDataEdgeProxy(t *testing.T) {
	var sawToken bool
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/api/perch-terminal/cli-auth/config":
			_, _ = w.Write([]byte(`{"ok":true,"supabaseAnonKey":"anon-key"}`))
		case "/data-edge/auth/v1/token":
			sawToken = true
			if r.URL.Query().Get("grant_type") != "pkce" {
				t.Errorf("grant_type = %q, want pkce", r.URL.Query().Get("grant_type"))
			}
			if got := r.Header.Get("apikey"); got != "anon-key" {
				t.Errorf("apikey = %q", got)
			}
			if got := r.Header.Get("Authorization"); got != "Bearer anon-key" {
				t.Errorf("Authorization = %q", got)
			}
			raw := make([]byte, 512)
			n, _ := r.Body.Read(raw)
			if !strings.Contains(string(raw[:n]), `"auth_code":"the-code"`) ||
				!strings.Contains(string(raw[:n]), `"code_verifier":"the-verifier"`) {
				t.Errorf("token body = %s", raw[:n])
			}
			_, _ = w.Write([]byte(`{"access_token":"pt","refresh_token":"pr","expires_in":3600,"user":{"email":"perch@example.com"}}`))
		default:
			http.NotFound(w, r)
		}
	}))
	defer srv.Close()

	oldURL := perchPKCEAppURL
	perchPKCEAppURL = srv.URL
	t.Cleanup(func() { perchPKCEAppURL = oldURL })

	handler := NewOAuthHandler(nil)
	req := httptest.NewRequest(http.MethodPost, "/api/oauth/pkce/exchange",
		strings.NewReader(`{"provider":"perch-cli","login":"github","code":"the-code","codeVerifier":"the-verifier","redirectUri":"http://localhost:20130/callback"}`))
	rec := httptest.NewRecorder()
	handler.HandlePKCEExchange(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("expected 200, got %d: %s", rec.Code, rec.Body.String())
	}
	if !sawToken {
		t.Fatal("token endpoint was not called")
	}
	if !strings.Contains(rec.Body.String(), `"status":"authorized"`) {
		t.Errorf("response = %s", rec.Body.String())
	}
}
