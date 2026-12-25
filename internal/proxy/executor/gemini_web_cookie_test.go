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

func TestGeminiWebEmailFromHTML(t *testing.T) {
	cases := []struct {
		name string
		html string
		want string
	}{
		{
			name: "named email field",
			html: `<script>window.WIZ_global_data={"email":"user@example.com"};</script>`,
			want: "user@example.com",
		},
		{
			name: "display email field",
			html: `<script>{"displayEmail":"display@example.com"}</script>`,
			want: "display@example.com",
		},
		{
			name: "escaped at sign",
			html: `<script>{"email":"escaped\u0040example.com"}</script>`,
			want: "escaped@example.com",
		},
		{
			name: "anonymous page",
			html: `<html>no account here</html>`,
			want: "",
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if got := GeminiWebEmailFromHTML(tc.html); got != tc.want {
				t.Errorf("GeminiWebEmailFromHTML() = %q, want %q", got, tc.want)
			}
		})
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
