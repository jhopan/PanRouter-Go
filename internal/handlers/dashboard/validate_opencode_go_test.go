package dashboard

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"net/http"
	"testing"
)

// TestValidateOpencodeGo_SendsSessionHeaderAndJudgesTheKey pins the fix: the Go
// lane answers 400 missing_session_id when the probe carries no session header,
// and a probe that accepted any status other than 401/403 then called every key
// working — wrong ones included (decolua/9router bf5c4192).
func TestValidateOpencodeGo_SendsSessionHeaderAndJudgesTheKey(t *testing.T) {
	tests := []struct {
		name      string
		status    int
		body      string
		wantValid bool
	}{
		{"200 is a working key", http.StatusOK, `{"choices":[]}`, true},
		{"400 missing_session_id is not a working key", http.StatusBadRequest,
			`{"error":{"message":"missing_session_id"}}`, false},
		{"401 is not", http.StatusUnauthorized, `{"error":{"message":"invalid api key"}}`, false},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			calls := withProbeStub(t, func(int, capturedProbe) (int, []byte, error) {
				return tt.status, []byte(tt.body), nil
			})
			got := validateOpencodeGo(context.Background(), "sk-opencode-go-test", nil)
			if got.valid != tt.wantValid {
				t.Errorf("valid = %v, want %v (message %q)", got.valid, tt.wantValid, got.message)
			}
			if len(*calls) != 1 {
				t.Fatalf("probes = %d, want 1", len(*calls))
			}
			p := (*calls)[0]
			if p.url != "https://opencode.ai/inference/go/openai/v1/chat/completions" {
				t.Errorf("url = %q, want the Go lane's chat endpoint", p.url)
			}
			// The session id is derived from the key, so a probe repeats one
			// session without storing or logging the key itself.
			sum := sha256.Sum256([]byte("sk-opencode-go-test"))
			wantSession := "validate-" + hex.EncodeToString(sum[:8])
			if got := p.headers.Get("x-opencode-session"); got != wantSession {
				t.Errorf("x-opencode-session = %q, want %q", got, wantSession)
			}
			if auth := p.headers.Get("Authorization"); auth != "Bearer sk-opencode-go-test" {
				t.Errorf("Authorization = %q, want the key as a bearer token", auth)
			}
		})
	}
}
