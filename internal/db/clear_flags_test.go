package db

import (
	"context"
	"encoding/json"
	"testing"
)

func TestClearAllConnectionFlags_LiftsEveryBlockAndKeepsCredentials(t *testing.T) {
	repo, cleanup := setupHealthConnTestDB(t)
	defer cleanup()
	insertTestConn(t, repo)

	_, err := repo.RawDB().Exec(`UPDATE providerConnections SET data = ? WHERE id = 'conn-1'`, `{
		"apiKey":"sk-keep","projectId":"proj-1",
		"modelLock_gpt-4o":"2099-01-01T00:00:00Z",
		"rateLimitedUntil":"2099-01-01T00:00:00Z",
		"quotaExhaustedUntil":"2099-01-01T00:00:00Z",
		"oauthLockedUntil":"2099-01-01T00:00:00Z",
		"accountLockedUntil":"2099-01-01T00:00:00Z",
		"bannedUntil":"2099-01-01T00:00:00Z","banReason":"403",
		"errorCode":"rate_limit","lastError":{"message":"429"},"lastErrorAt":"2026-01-01T00:00:00Z",
		"backoffLevel":5,"oauthFailureCount":3,"accountBanFailureCount":4,
		"testStatus":"unavailable","status":"error"
	}`)
	if err != nil {
		t.Fatalf("seed connection: %v", err)
	}

	count, err := repo.ClearAllConnectionFlags(context.Background())
	if err != nil {
		t.Fatalf("ClearAllConnectionFlags: %v", err)
	}
	if count != 1 {
		t.Fatalf("cleared connections = %d, want 1", count)
	}

	var data map[string]any
	if err := json.Unmarshal([]byte(readConnData(t, repo, "conn-1")), &data); err != nil {
		t.Fatalf("decode data: %v", err)
	}
	for _, field := range []string{
		"modelLock_gpt-4o", "rateLimitedUntil", "quotaExhaustedUntil", "oauthLockedUntil",
		"accountLockedUntil", "bannedUntil", "banReason", "errorCode", "lastError", "lastErrorAt",
	} {
		if data[field] != nil {
			t.Errorf("%s = %v, want null", field, data[field])
		}
	}
	for _, field := range []string{"backoffLevel", "oauthFailureCount", "accountBanFailureCount"} {
		if got, _ := data[field].(float64); got != 0 {
			t.Errorf("%s = %v, want 0", field, data[field])
		}
	}
	if data["testStatus"] != "active" || data["status"] != "active" {
		t.Errorf("status fields = %v/%v, want active/active", data["testStatus"], data["status"])
	}
	if data["apiKey"] != "sk-keep" || data["projectId"] != "proj-1" {
		t.Errorf("credentials changed: apiKey=%v projectId=%v", data["apiKey"], data["projectId"])
	}
}
