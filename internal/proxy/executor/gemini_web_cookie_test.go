package executor

import (
	"strings"
	"testing"
)

func TestGeminiWebCookieHeaderExpandsCookieEditorJSON(t *testing.T) {
	raw := `[
		{"domain": ".google.com", "name": "__Secure-1PSID", "value": "sid-value", "httpOnly": true},
		{"domain": ".google.com", "name": "__Secure-1PSIDTS", "value": "ts-value", "secure": true}
	]`
	got := GeminiWebCookieHeader(raw)
	want := "__Secure-1PSID=sid-value; __Secure-1PSIDTS=ts-value"
	if got != want {
		t.Fatalf("GeminiWebCookieHeader() = %q, want %q", got, want)
	}
	if strings.ContainsAny(got, "\r\n") {
		t.Fatalf("expanded cookie header still carries newlines: %q", got)
	}
}

func TestGeminiWebSessionForCredentialNormalizesCookieJSON(t *testing.T) {
	raw := `[
		{"domain": ".google.com", "name": "__Secure-1PSID", "value": "sid-session"},
		{"domain": ".google.com", "name": "__Secure-1PSIDTS", "value": "ts-session"}
	]`
	want := "__Secure-1PSID=sid-session; __Secure-1PSIDTS=ts-session"
	session := geminiWebSessionForCredential(raw)
	t.Cleanup(func() { geminiWebEvictSession(want) })
	if session.cookie != want {
		t.Fatalf("session cookie = %q, want %q", session.cookie, want)
	}
	if strings.ContainsAny(session.cookie, "\r\n") {
		t.Fatalf("session cookie still carries newlines: %q", session.cookie)
	}
}
