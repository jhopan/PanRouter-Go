package db

import (
	"context"
	"fmt"
	"testing"
	"time"
)

func TestClearExpiredConnectionErrors(t *testing.T) {
	now := time.Date(2026, 12, 22, 12, 0, 0, 0, time.UTC)
	past := now.Add(-time.Hour).Format(time.RFC3339)
	future := now.Add(time.Hour).Format(time.RFC3339)

	tests := []struct {
		name        string
		raw         string
		wantCleared bool
	}{
		{
			name: "expired quota park is cleared",
			raw: fmt.Sprintf(`{"quotaExhaustedUntil":%q,"rateLimitedUntil":%q,`+
				`"lastError":{"message":"Quota exhausted — resets %s"},`+
				`"errorCode":429,"testStatus":"unavailable","status":"error","backoffLevel":2}`, past, past, past),
			wantCleared: true,
		},
		{
			name: "future quota park is kept",
			raw: fmt.Sprintf(`{"quotaExhaustedUntil":%q,"rateLimitedUntil":%q,`+
				`"lastError":{"message":"Quota exhausted — resets %s"},`+
				`"errorCode":429,"testStatus":"unavailable","status":"error"}`, future, future, future),
			wantCleared: false,
		},
		{
			name: "expired quota with live rate limit is kept",
			raw: fmt.Sprintf(`{"quotaExhaustedUntil":%q,"rateLimitedUntil":%q,`+
				`"lastError":{"message":"Quota exhausted — resets %s"},"errorCode":429}`, past, future, past),
			wantCleared: false,
		},
		{
			name: "expired rate limit with permanent auth error is kept",
			raw: fmt.Sprintf(`{"rateLimitedUntil":%q,"lastError":{"message":"Invalid API key"},`+
				`"errorCode":401,"testStatus":"unavailable","status":"error"}`, past),
			wantCleared: false,
		},
		{
			name: "reauth_required is never cleared",
			raw: fmt.Sprintf(`{"quotaExhaustedUntil":%q,"rateLimitedUntil":%q,`+
				`"lastError":{"message":"Quota exhausted — resets %s"},"errorCode":429,`+
				`"testStatus":"reauth_required"}`, past, past, past),
			wantCleared: false,
		},
		{
			name: "expired rate limit error is cleared",
			raw: fmt.Sprintf(`{"rateLimitedUntil":%q,"lastError":{"message":"Rate limit exceeded"},`+
				`"errorCode":429,"testStatus":"unavailable","status":"error"}`, past),
			wantCleared: true,
		},
		{
			name: "expired quota with live model lock is kept",
			raw: fmt.Sprintf(`{"quotaExhaustedUntil":%q,"rateLimitedUntil":%q,`+
				`"lastError":{"message":"Quota exhausted — resets %s"},"errorCode":429,`+
				`"modelLock_gpt-4":%q}`, past, past, past, future),
			wantCleared: false,
		},
		{
			name: "expired verification park is cleared",
			raw: fmt.Sprintf(`{"rateLimitedUntil":%q,`+
				`"lastError":{"message":"Verification required (VALIDATION_REQUIRED)"},`+
				`"errorCode":403,"testStatus":"error","status":"error",`+
				`"providerSpecificData":{"verificationReason":"VALIDATION_REQUIRED","verificationUrl":"https://accounts.google.com/verify"}}`, past),
			wantCleared: true,
		},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			repo, cleanup := setupHealthConnTestDB(t)
			defer cleanup()
			insertTestConn(t, repo)
			if err := repo.UpdateConnectionData("conn-1", tc.raw); err != nil {
				t.Fatalf("UpdateConnectionData: %v", err)
			}

			cleared, err := repo.ClearExpiredConnectionErrors(context.Background(), now)
			if err != nil {
				t.Fatalf("ClearExpiredConnectionErrors: %v", err)
			}
			wantCount := 0
			if tc.wantCleared {
				wantCount = 1
			}
			if cleared != wantCount {
				t.Fatalf("cleared = %d, want %d", cleared, wantCount)
			}

			data := decodeConnData(t, readConnData(t, repo, "conn-1"))
			if tc.wantCleared {
				for _, key := range []string{"quotaExhaustedUntil", "rateLimitedUntil", "lastError", "lastErrorAt", "errorCode"} {
					if data[key] != nil {
						t.Errorf("%s = %v, want nil", key, data[key])
					}
				}
				if data["testStatus"] != "active" || data["status"] != "active" {
					t.Errorf("status = %v/%v, want active/active", data["testStatus"], data["status"])
				}
				if level, _ := data["backoffLevel"].(float64); level != 0 {
					t.Errorf("backoffLevel = %v, want 0", data["backoffLevel"])
				}
				if psd, _ := data["providerSpecificData"].(map[string]any); len(psd) > 0 {
					if _, ok := psd["verificationReason"]; ok {
						t.Errorf("verificationReason survived expired-park cleanup: %v", psd)
					}
					if _, ok := psd["verificationUrl"]; ok {
						t.Errorf("verificationUrl survived expired-park cleanup: %v", psd)
					}
				}
			} else if _, ok := data["lastError"]; !ok {
				t.Errorf("lastError was cleared on a case that must keep it: %v", data)
			}
		})
	}
}
