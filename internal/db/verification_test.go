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

func TestClearConnectionVerificationPark_OnlyLiftsVerification(t *testing.T) {
	repo, cleanup := setupHealthConnTestDB(t)
	defer cleanup()
	insertTestConn(t, repo)

	until := time.Now().UTC().Add(24 * time.Hour).Truncate(time.Second)
	if err := repo.MarkConnectionVerificationRequired("conn-1", "VALIDATION_REQUIRED", "Verification required (VALIDATION_REQUIRED)", "https://accounts.google.com/verify", until); err != nil {
		t.Fatalf("MarkConnectionVerificationRequired: %v", err)
	}
	if err := repo.ClearConnectionVerificationPark("conn-1"); err != nil {
		t.Fatalf("ClearConnectionVerificationPark: %v", err)
	}
	var data map[string]any
	if err := json.Unmarshal([]byte(readConnData(t, repo, "conn-1")), &data); err != nil {
		t.Fatalf("decode: %v", err)
	}
	if data["status"] != "active" || data["testStatus"] != "active" {
		t.Errorf("status = %v/%v, want active/active", data["status"], data["testStatus"])
	}
	if data["rateLimitedUntil"] != nil || data["lastError"] != nil || data["errorCode"] != nil {
		t.Errorf("verification park fields survived: %v", data)
	}
	if psd, _ := data["providerSpecificData"].(map[string]any); len(psd) > 0 {
		if _, ok := psd["verificationReason"]; ok {
			t.Errorf("verificationReason survived: %v", psd)
		}
		if _, ok := psd["verificationUrl"]; ok {
			t.Errorf("verificationUrl survived: %v", psd)
		}
	}

	// A normal quota park must not be touched by verification cleanup.
	quotaUntil := time.Now().UTC().Add(7 * 24 * time.Hour).Truncate(time.Second)
	if err := repo.LockConnectionQuotaExhausted("conn-1", quotaUntil, 2, 429); err != nil {
		t.Fatalf("LockConnectionQuotaExhausted: %v", err)
	}
	if err := repo.ClearConnectionVerificationPark("conn-1"); err != nil {
		t.Fatalf("ClearConnectionVerificationPark after quota park: %v", err)
	}
	data = map[string]any{}
	if err := json.Unmarshal([]byte(readConnData(t, repo, "conn-1")), &data); err != nil {
		t.Fatalf("decode quota park: %v", err)
	}
	if data["quotaExhaustedUntil"] == nil || data["rateLimitedUntil"] == nil {
		t.Errorf("quota park was cleared by verification cleanup: %v", data)
	}
}

func TestClearConnectionRateLimit_ClearsVerificationMetadata(t *testing.T) {
	repo, cleanup := setupHealthConnTestDB(t)
	defer cleanup()
	insertTestConn(t, repo)

	if err := repo.MarkConnectionVerificationRequired("conn-1", "VALIDATION_REQUIRED", "Verification required (VALIDATION_REQUIRED)", "https://accounts.google.com/verify", time.Now().UTC().Add(24*time.Hour)); err != nil {
		t.Fatalf("MarkConnectionVerificationRequired: %v", err)
	}
	if err := repo.ClearConnectionRateLimit("conn-1"); err != nil {
		t.Fatalf("ClearConnectionRateLimit: %v", err)
	}
	var data map[string]any
	if err := json.Unmarshal([]byte(readConnData(t, repo, "conn-1")), &data); err != nil {
		t.Fatalf("decode: %v", err)
	}
	if data["testStatus"] != "active" || data["status"] != "active" {
		t.Errorf("status = %v/%v, want active/active", data["status"], data["testStatus"])
	}
	if psd, _ := data["providerSpecificData"].(map[string]any); len(psd) > 0 {
		if _, ok := psd["verificationReason"]; ok {
			t.Errorf("verificationReason survived successful request: %v", psd)
		}
		if _, ok := psd["verificationUrl"]; ok {
			t.Errorf("verificationUrl survived successful request: %v", psd)
		}
	}
}
