package browserlogin

import "testing"

func TestExtractGrokSessionCookies(t *testing.T) {
	cookies := []browserCookie{
		{Name: "sso", Value: "sso-1", Domain: ".grok.com"},
		{Name: "sso-rw", Value: "rw-1", Domain: ".grok.com"},
		{Name: "cf_clearance", Value: "cf-1", Domain: "grok.com"},
		{Name: "other", Value: "x", Domain: ".example.com"},
	}
	got, ok := extractGrokSessionCookies(cookies)
	if !ok {
		t.Fatal("expected a Grok session")
	}
	if got != "sso=sso-1; sso-rw=rw-1; cf_clearance=cf-1" {
		t.Errorf("header = %q", got)
	}

	if _, ok := extractGrokSessionCookies([]browserCookie{{Name: "sso-rw", Value: "rw", Domain: ".grok.com"}}); ok {
		t.Error("a cookie set without sso is not a Grok session")
	}
	if _, ok := extractGrokSessionCookies([]browserCookie{{Name: "sso", Value: "s", Domain: ".example.com"}}); ok {
		t.Error("sso on another domain must be ignored")
	}
}
