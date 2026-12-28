package browserlogin

import (
	"strings"
	"testing"
)

func TestExtractChatGPTSessionCookies(t *testing.T) {
	tests := []struct {
		name    string
		cookies []browserCookie
		wantOK  bool
		wantSub string
	}{
		{
			name: "signed in with single session token",
			cookies: []browserCookie{
				{Domain: ".chatgpt.com", Name: "__Secure-next-auth.session-token", Value: "tok-1"},
				{Domain: "chatgpt.com", Name: "oai-did", Value: "did-1"},
				{Domain: ".google.com", Name: "SID", Value: "ignore-me"},
			},
			wantOK:  true,
			wantSub: "__Secure-next-auth.session-token=tok-1; oai-did=did-1",
		},
		{
			name: "signed in with chunked session token",
			cookies: []browserCookie{
				{Domain: ".chatgpt.com", Name: "__Secure-next-auth.session-token.0", Value: "part-0"},
				{Domain: ".chatgpt.com", Name: "__Secure-next-auth.session-token.1", Value: "part-1"},
			},
			wantOK:  true,
			wantSub: "__Secure-next-auth.session-token.0=part-0; __Secure-next-auth.session-token.1=part-1",
		},
		{
			name: "anonymous visitor without session token",
			cookies: []browserCookie{
				{Domain: ".chatgpt.com", Name: "oai-did", Value: "did-only"},
				{Domain: ".chatgpt.com", Name: "__Host-next-auth.csrf-token", Value: "csrf"},
			},
			wantOK: false,
		},
		{
			name: "ignores suffix-spoofed domain",
			cookies: []browserCookie{
				{Domain: "notchatgpt.com", Name: "__Secure-next-auth.session-token", Value: "tok-bad"},
			},
			wantOK: false,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got, ok := extractChatGPTSessionCookies(tt.cookies)
			if ok != tt.wantOK {
				t.Fatalf("ok = %v, want %v (got=%q)", ok, tt.wantOK, got)
			}
			if tt.wantOK {
				if got != tt.wantSub {
					t.Errorf("got = %q, want %q", got, tt.wantSub)
				}
				if strings.Contains(got, "ignore-me") {
					t.Errorf("included non-chatgpt cookie: %q", got)
				}
			}
		})
	}
}
