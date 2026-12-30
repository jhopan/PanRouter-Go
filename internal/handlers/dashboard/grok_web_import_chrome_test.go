package dashboard

import (
	"context"
	json "encoding/json/v2"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"panrouter/proxy/internal/browsercookies"
	"panrouter/proxy/internal/browserlogin"
)

func TestGrokWebBrowserLoginAnswersTheCapturedSession(t *testing.T) {
	previous := grokBrowserLoginRun
	t.Cleanup(func() { grokBrowserLoginRun = previous })
	grokBrowserLoginRun = func(context.Context) (*browserlogin.Result, error) {
		return &browserlogin.Result{CookieHeader: "sso=sso-1; sso-rw=rw-1"}, nil
	}

	rec := httptest.NewRecorder()
	request := httptest.NewRequest(http.MethodPost, "/api/providers/grok-web/browser-login", nil)
	(&DashboardHandler{}).HandleGrokWebBrowserLogin(rec, request)

	if rec.Code != http.StatusOK {
		t.Fatalf("status = %d, want 200 (body: %s)", rec.Code, rec.Body.String())
	}
	if !strings.Contains(rec.Body.String(), "sso=sso-1") {
		t.Errorf("answer carries no session: %s", rec.Body.String())
	}
}

func TestGrokWebImportChromeAnswersTheSession(t *testing.T) {
	origFind := browserCookiesFindDB
	origRead := browserCookiesReadDomain
	t.Cleanup(func() {
		browserCookiesFindDB = origFind
		browserCookiesReadDomain = origRead
	})

	browserCookiesFindDB = func(string) (string, error) { return "/tmp/profile/Cookies", nil }
	browserCookiesReadDomain = func(_ context.Context, _ string, domain string) (*browsercookies.Result, error) {
		if domain != grokCookieDomain {
			t.Errorf("domain = %q, want %q", domain, grokCookieDomain)
		}
		return &browsercookies.Result{
			Header: "sso=sso-1; sso-rw=rw-1",
			Cookies: []browsercookies.Cookie{
				{Name: "sso", Value: "sso-1"},
				{Name: "sso-rw", Value: "rw-1"},
			},
		}, nil
	}

	rec := httptest.NewRecorder()
	request := httptest.NewRequest(http.MethodPost, "/api/providers/grok-web/import-chrome", strings.NewReader("{}"))
	(&DashboardHandler{}).HandleGrokWebImportChrome(rec, request)

	if rec.Code != http.StatusOK {
		t.Fatalf("status = %d, want 200 (body: %s)", rec.Code, rec.Body.String())
	}
	var out struct {
		Cookie string `json:"cookie"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &out); err != nil {
		t.Fatalf("unmarshal: %v", err)
	}
	if !strings.Contains(out.Cookie, "sso=sso-1") {
		t.Errorf("cookie = %q, want sso cookie", out.Cookie)
	}
}

func TestGrokWebImportChromeRequiresSSO(t *testing.T) {
	origFind := browserCookiesFindDB
	origRead := browserCookiesReadDomain
	t.Cleanup(func() {
		browserCookiesFindDB = origFind
		browserCookiesReadDomain = origRead
	})

	browserCookiesFindDB = func(string) (string, error) { return "/tmp/profile/Cookies", nil }
	browserCookiesReadDomain = func(context.Context, string, string) (*browsercookies.Result, error) {
		return &browsercookies.Result{
			Header:  "_fbp=fb-only",
			Cookies: []browsercookies.Cookie{{Name: "_fbp", Value: "fb-only"}},
		}, nil
	}

	rec := httptest.NewRecorder()
	request := httptest.NewRequest(http.MethodPost, "/api/providers/grok-web/import-chrome", strings.NewReader("{}"))
	(&DashboardHandler{}).HandleGrokWebImportChrome(rec, request)

	if rec.Code != http.StatusNotFound {
		t.Fatalf("status = %d, want 404 (body: %s)", rec.Code, rec.Body.String())
	}
}
