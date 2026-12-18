package chat

import (
	"net/http"
	"strings"
	"testing"
	"time"

	"panrouter/proxy/internal/db"
	"panrouter/proxy/internal/providers"
	"panrouter/proxy/internal/proxy"
)

func TestAntigravityVerificationGateReadsReasonAndURL(t *testing.T) {
	body := []byte(`{"error":{"code":403,"message":"You must verify your account to continue","status":"PERMISSION_DENIED","details":[{"reason":"VALIDATION_REQUIRED","metadata":{"validation_url":"https://accounts.google.com/verify?x=1"}}]}}`)
	ue := &proxy.UpstreamError{StatusCode: http.StatusForbidden, Body: body}
	reason, url := antigravityVerificationGate("antigravity", ue, extractErrorText(body))
	if reason != "VALIDATION_REQUIRED" {
		t.Errorf("reason = %q, want VALIDATION_REQUIRED", reason)
	}
	if url == "" {
		t.Errorf("validation url missing")
	}
	age := &proxy.UpstreamError{StatusCode: http.StatusForbidden, Body: []byte(`{"error":{"message":"RESTRICTED_AGE"}}`)}
	if reason, _ := antigravityVerificationGate("antigravity", age, extractErrorText(age.Body)); reason != "RESTRICTED_AGE" {
		t.Errorf("age reason = %q, want RESTRICTED_AGE", reason)
	}
	if reason, _ := antigravityVerificationGate("deepseek", ue, "validation_required"); reason != "" {
		t.Errorf("non-antigravity provider matched: %q", reason)
	}
}

func TestAntigravityGeminiQuotaParksConnectionAsError(t *testing.T) {
	database, cleanup := setupChatTestDB(t)
	defer cleanup()
	seedConnDB(t, database, "antigravity", "ag-quota", "tok", "https://example.invalid")
	h := NewChatHandler(db.NewRepo(database))

	body := []byte(`{"error":{"code":429,"message":"Individual quota reached. Resets in 5h.","status":"RESOURCE_EXHAUSTED"}}`)
	ue := &proxy.UpstreamError{StatusCode: http.StatusTooManyRequests, Body: body}
	errorText := extractErrorText(body)
	cls := providers.ClassifyErrorForProvider(http.StatusTooManyRequests, errorText, 0, "antigravity")

	if !isAntigravityAccountQuotaRefusal("antigravity", "gemini-3.8-flash-high", ue, errorText, cls) {
		t.Fatal("Gemini quota refusal should be account-scoped for Antigravity")
	}
	if isAntigravityAccountQuotaRefusal("antigravity", "claude-sonnet-4-6", ue, errorText, cls) {
		t.Fatal("Claude refusal must stay model-scoped")
	}

	until := time.Now().UTC().Add(5 * time.Hour).Truncate(time.Second)
	if !h.parkQuotaExhausted("ag-quota", ue, "antigravity", errorText, cls, until) {
		t.Fatal("parkQuotaExhausted returned false for a quota verdict")
	}
	_, stored := quotaParkedConn(t, database, "ag-quota")
	park, _ := stored["quotaExhaustedUntil"].(string)
	if park == "" {
		t.Fatalf("no quotaExhaustedUntil written: %v", stored)
	}
	if status, _ := stored["testStatus"].(string); status != providers.StatusUnavailable {
		t.Errorf("testStatus = %q, want %q", status, providers.StatusUnavailable)
	}
	lastError, _ := stored["lastError"].(map[string]any)
	if msg, _ := lastError["message"].(string); !strings.Contains(msg, "Quota exhausted — resets "+park) {
		t.Errorf("lastError = %v, want reset sentence naming %s", stored["lastError"], park)
	}
}
