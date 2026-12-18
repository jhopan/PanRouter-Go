package db

import (
	"encoding/json"
	"testing"
	"time"
)

func TestMarkConnectionVerificationRequired_ThenReleaseClearsIt(t *testing.T) {
	repo, cleanup := setupHealthConnTestDB(t)
	defer cleanup()
	insertTestConn(t, repo)

	until := time.Now().UTC().Add(24 * time.Hour).Truncate(time.Second)
	if err := repo.MarkConnectionVerificationRequired("conn-1", "VALIDATION_REQUIRED", "Verification required (VALIDATION_REQUIRED)", "https://accounts.google.com/verify?x=1", until); err != nil {
		t.Fatalf("MarkConnectionVerificationRequired: %v", err)
	}
	var data map[string]any
	if err := json.Unmarshal([]byte(readConnData(t, repo, "conn-1")), &data); err != nil {
		t.Fatalf("decode: %v", err)
	}
	if data["testStatus"] != "error" || data["status"] != "error" {
		t.Errorf("status = %v/%v, want error/error", data["testStatus"], data["status"])
	}
	psd, _ := data["providerSpecificData"].(map[string]any)
	if psd["verificationReason"] != "VALIDATION_REQUIRED" || psd["verificationUrl"] == "" {
		t.Errorf("verification metadata = %v", psd)
	}
	lastError, _ := data["lastError"].(map[string]any)
	if msg, _ := lastError["message"].(string); msg == "" {
		t.Errorf("lastError = %v, want a message", data["lastError"])
	}
	if got, _ := data["rateLimitedUntil"].(string); got == "" {
		t.Errorf("rateLimitedUntil missing, want %s", until.Format(time.RFC3339))
	}

	if err := repo.ReleaseConnectionBlocks("conn-1"); err != nil {
		t.Fatalf("ReleaseConnectionBlocks: %v", err)
	}
	data = map[string]any{}
	if err := json.Unmarshal([]byte(readConnData(t, repo, "conn-1")), &data); err != nil {
		t.Fatalf("decode after release: %v", err)
	}
	if data["testStatus"] != "active" {
		t.Errorf("testStatus = %v, want active", data["testStatus"])
	}
	psd, _ = data["providerSpecificData"].(map[string]any)
	if _, ok := psd["verificationReason"]; ok {
		t.Errorf("verificationReason survived release: %v", psd)
	}
	if _, ok := psd["verificationUrl"]; ok {
		t.Errorf("verificationUrl survived release: %v", psd)
	}
}
