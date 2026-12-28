package dashboard

import (
	"context"
	json "encoding/json/v2"
	"errors"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"panrouter/proxy/internal/browsercookies"
	"panrouter/proxy/internal/browserlogin"
)

func TestChatGptWebBrowserLoginAnswersTheCapturedSession(t *testing.T) {
	previous := chatGptBrowserLoginRun
	t.Cleanup(func() { chatGptBrowserLoginRun = previous })
	chatGptBrowserLoginRun = func(context.Context) (*browserlogin.Result, error) {
		return &browserlogin.Result{CookieHeader: "__Secure-next-auth.session-token=sess-1; oai-did=did-1"}, nil
	}

	rec := httptest.NewRecorder()
	request := httptest.NewRequest(http.MethodPost, "/api/providers/chatgpt-web/browser-login", nil)
	(&DashboardHandler{}).HandleChatGptWebBrowserLogin(rec, request)

	if rec.Code != http.StatusOK {
		t.Fatalf("status = %d, want 200 (body: %s)", rec.Code, rec.Body.String())
	}
	if !strings.Contains(rec.Body.String(), "__Secure-next-auth.session-token=sess-1") {
		t.Errorf("answer carries no session: %s", rec.Body.String())
	}
}

func TestChatGptWebBrowserLoginErrors(t *testing.T) {
	tests := []struct {
		name       string
		err        error
		wantStatus int
	}{
		{name: "missing browser", err: browserlogin.ErrNoBrowser, wantStatus: http.StatusNotImplemented},
		{name: "closed before sign-in", err: browserlogin.ErrNoChatGPTSignIn, wantStatus: http.StatusBadRequest},
		{name: "timeout", err: context.DeadlineExceeded, wantStatus: http.StatusGatewayTimeout},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			previous := chatGptBrowserLoginRun
			t.Cleanup(func() { chatGptBrowserLoginRun = previous })
			chatGptBrowserLoginRun = func(context.Context) (*browserlogin.Result, error) {
				return nil, tt.err
			}

			rec := httptest.NewRecorder()
			request := httptest.NewRequest(http.MethodPost, "/api/providers/chatgpt-web/browser-login", nil)
			(&DashboardHandler{}).HandleChatGptWebBrowserLogin(rec, request)
			if rec.Code != tt.wantStatus {
				t.Fatalf("status = %d, want %d (body: %s)", rec.Code, tt.wantStatus, rec.Body.String())
			}
		})
	}
}

func TestChatGptWebImportChromeAnswersTheSession(t *testing.T) {
	origFind := browserCookiesFindDB
	origRead := browserCookiesReadDomain
	t.Cleanup(func() {
		browserCookiesFindDB = origFind
		browserCookiesReadDomain = origRead
	})

	browserCookiesFindDB = func(string) (string, error) { return "/tmp/profile/Cookies", nil }
	browserCookiesReadDomain = func(_ context.Context, _ string, domain string) (*browsercookies.Result, error) {
		if domain != chatGptCookieDomain {
			t.Errorf("domain = %q, want %q", domain, chatGptCookieDomain)
		}
		return &browsercookies.Result{
			Header: "__Secure-next-auth.session-token=sess-1; oai-did=did-1",
			Cookies: []browsercookies.Cookie{
				{Name: "__Secure-next-auth.session-token", Value: "sess-1"},
				{Name: "oai-did", Value: "did-1"},
			},
		}, nil
	}

	rec := httptest.NewRecorder()
	request := httptest.NewRequest(http.MethodPost, "/api/providers/chatgpt-web/import-chrome", strings.NewReader("{}"))
	(&DashboardHandler{}).HandleChatGptWebImportChrome(rec, request)

	if rec.Code != http.StatusOK {
		t.Fatalf("status = %d, want 200 (body: %s)", rec.Code, rec.Body.String())
	}
	var out struct {
		Cookie  string `json:"cookie"`
		Warning string `json:"warning"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &out); err != nil {
		t.Fatalf("unmarshal: %v", err)
	}
	if !strings.Contains(out.Cookie, "__Secure-next-auth.session-token=sess-1") {
		t.Errorf("cookie = %q, want session token", out.Cookie)
	}
}

func TestChatGptWebImportChromeRequiresSessionToken(t *testing.T) {
	origFind := browserCookiesFindDB
	origRead := browserCookiesReadDomain
	t.Cleanup(func() {
		browserCookiesFindDB = origFind
		browserCookiesReadDomain = origRead
	})

	browserCookiesFindDB = func(string) (string, error) { return "/tmp/profile/Cookies", nil }
	browserCookiesReadDomain = func(context.Context, string, string) (*browsercookies.Result, error) {
		return &browsercookies.Result{
			Header: "oai-did=did-only",
			Cookies: []browsercookies.Cookie{
				{Name: "oai-did", Value: "did-only"},
			},
		}, nil
	}

	rec := httptest.NewRecorder()
	request := httptest.NewRequest(http.MethodPost, "/api/providers/chatgpt-web/import-chrome", strings.NewReader("{}"))
	(&DashboardHandler{}).HandleChatGptWebImportChrome(rec, request)

	if rec.Code != http.StatusNotFound {
		t.Fatalf("status = %d, want 404 (body: %s)", rec.Code, rec.Body.String())
	}
}

func TestChatGptWebImportChromeWarnsAboutRunningBrowser(t *testing.T) {
	origFind := browserCookiesFindDB
	origRead := browserCookiesReadDomain
	t.Cleanup(func() {
		browserCookiesFindDB = origFind
		browserCookiesReadDomain = origRead
	})

	profileDir := t.TempDir()
	dbPath := filepath.Join(profileDir, "Default", "Cookies")
	if err := os.MkdirAll(filepath.Dir(dbPath), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(profileDir, "SingletonLock"), []byte("1"), 0o600); err != nil {
		t.Fatal(err)
	}

	browserCookiesFindDB = func(string) (string, error) { return dbPath, nil }
	browserCookiesReadDomain = func(context.Context, string, string) (*browsercookies.Result, error) {
		return &browsercookies.Result{
			Header: "__Secure-next-auth.session-token=sess-1",
			Cookies: []browsercookies.Cookie{
				{Name: "__Secure-next-auth.session-token", Value: "sess-1"},
			},
		}, nil
	}

	rec := httptest.NewRecorder()
	request := httptest.NewRequest(http.MethodPost, "/api/providers/chatgpt-web/import-chrome", strings.NewReader("{}"))
	(&DashboardHandler{}).HandleChatGptWebImportChrome(rec, request)

	if rec.Code != http.StatusOK {
		t.Fatalf("status = %d, want 200 (body: %s)", rec.Code, rec.Body.String())
	}
	if !strings.Contains(rec.Body.String(), "running") {
		t.Errorf("expected running browser warning, got: %s", rec.Body.String())
	}
}

func TestChatGptWebImportChromeSealedDatabase(t *testing.T) {
	origFind := browserCookiesFindDB
	origRead := browserCookiesReadDomain
	t.Cleanup(func() {
		browserCookiesFindDB = origFind
		browserCookiesReadDomain = origRead
	})

	browserCookiesFindDB = func(string) (string, error) { return "/tmp/profile/Cookies", nil }
	browserCookiesReadDomain = func(context.Context, string, string) (*browsercookies.Result, error) {
		return nil, errors.Join(browsercookies.ErrNoKey, errors.New("locked"))
	}

	rec := httptest.NewRecorder()
	request := httptest.NewRequest(http.MethodPost, "/api/providers/chatgpt-web/import-chrome", strings.NewReader("{}"))
	(&DashboardHandler{}).HandleChatGptWebImportChrome(rec, request)

	if rec.Code != http.StatusNotImplemented {
		t.Fatalf("status = %d, want 501 (body: %s)", rec.Code, rec.Body.String())
	}
}
