package db

import (
	"context"
	"encoding/json"
	"fmt"
	"strings"
	"time"

	"panrouter/proxy/internal/providers"
)

// connectionFlagFields are the block fields a connection row can carry that
// keep it out of rotation or mark it unhealthy. Credentials and routing
// settings are deliberately not touched.
var connectionFlagFields = []string{
	"bannedUntil",
	"banReason",
	"rateLimitedUntil",
	"oauthLockedUntil",
	"accountLockedUntil",
	"quotaExhaustedUntil",
	"errorCode",
	"lastError",
	"lastErrorAt",
}

// ClearAllConnectionFlags lifts every block on every provider connection: the
// per-model locks, the account cooldowns, ban parks, error text and backoff
// counters. Used by the dashboard's "Clear all flags" action so a database
// restored from another server starts with a clean rotation state.
func (r *Repo) ClearAllConnectionFlags(ctx context.Context) (int, error) {
	pairs, err := r.listConnectionData("SELECT id, data FROM providerConnections")
	if err != nil {
		return 0, fmt.Errorf("clear all connection flags: %w", err)
	}
	tx, err := r.db.BeginTx(ctx, nil)
	if err != nil {
		return 0, fmt.Errorf("clear all connection flags: %w", err)
	}
	defer func() { _ = tx.Rollback() }()

	now := nowUTC()
	for _, p := range pairs {
		data := map[string]any{}
		if strings.TrimSpace(p.data) != "" {
			if err := json.Unmarshal([]byte(p.data), &data); err != nil {
				return 0, fmt.Errorf("clear all connection flags %s: %w", p.id, err)
			}
		}
		for k := range data {
			if strings.HasPrefix(k, modelLockPrefix) {
				data[k] = nil
			}
		}
		for _, field := range connectionFlagFields {
			data[field] = nil
		}
		data["backoffLevel"] = 0
		data["oauthFailureCount"] = 0
		data["accountBanFailureCount"] = 0
		data["testStatus"] = "active"
		data["status"] = "active"

		encoded, err := json.Marshal(data)
		if err != nil {
			return 0, fmt.Errorf("clear all connection flags %s: %w", p.id, err)
		}
		if _, err := tx.ExecContext(ctx,
			"UPDATE providerConnections SET data = ?, updatedAt = ? WHERE id = ?",
			string(encoded), now, p.id,
		); err != nil {
			return 0, fmt.Errorf("clear all connection flags %s: %w", p.id, err)
		}
	}
	if err := tx.Commit(); err != nil {
		return 0, fmt.Errorf("clear all connection flags: %w", err)
	}
	return len(pairs), nil
}

// ClearExpiredConnectionErrors removes the stale error state a quota or
// rate-limit park leaves behind once the reset instant it named has passed.
// The selector already ignores lapsed timestamps, so the account is routable
// again; clearing the stored error keeps the dashboard from showing a
// "Quota Exhausted" badge for an account that is no longer parked. Only
// quota/rate-limit errors are cleared, and only when no other block (live
// cooldown, ban, OAuth lock, model lock, or reauth_required) remains.
func (r *Repo) ClearExpiredConnectionErrors(ctx context.Context, now time.Time) (int, error) {
	pairs, err := r.listConnectionData("SELECT id, data FROM providerConnections")
	if err != nil {
		return 0, fmt.Errorf("clear expired connection errors: %w", err)
	}
	tx, err := r.db.BeginTx(ctx, nil)
	if err != nil {
		return 0, fmt.Errorf("clear expired connection errors: %w", err)
	}
	defer func() { _ = tx.Rollback() }()

	cleared := 0
	for _, p := range pairs {
		data := map[string]any{}
		if strings.TrimSpace(p.data) != "" {
			if err := json.Unmarshal([]byte(p.data), &data); err != nil {
				continue
			}
		}
		if !expiredQuotaOrRateError(data, now) {
			continue
		}
		data["quotaExhaustedUntil"] = nil
		data["rateLimitedUntil"] = nil
		data["lastError"] = nil
		data["lastErrorAt"] = nil
		data["errorCode"] = nil
		data["testStatus"] = providers.StatusActive
		data["status"] = providers.StatusActive
		data["backoffLevel"] = 0
		if psd, ok := data["providerSpecificData"].(map[string]any); ok {
			delete(psd, "verificationReason")
			delete(psd, "verificationUrl")
		}

		encoded, err := json.Marshal(data)
		if err != nil {
			return 0, fmt.Errorf("clear expired connection errors %s: %w", p.id, err)
		}
		if _, err := tx.ExecContext(ctx,
			"UPDATE providerConnections SET data = ?, updatedAt = ? WHERE id = ?",
			string(encoded), now.UTC().Format(time.RFC3339), p.id,
		); err != nil {
			return 0, fmt.Errorf("clear expired connection errors %s: %w", p.id, err)
		}
		cleared++
	}
	if err := tx.Commit(); err != nil {
		return 0, fmt.Errorf("clear expired connection errors: %w", err)
	}
	return cleared, nil
}

func expiredQuotaOrRateError(data map[string]any, now time.Time) bool {
	if len(data) == 0 {
		return false
	}
	if status, _ := data["testStatus"].(string); status == providers.StatusReauthRequired {
		return false
	}
	expired := false
	for _, key := range []string{"quotaExhaustedUntil", "rateLimitedUntil"} {
		if until, ok := readTimestampField(data, key); ok && !until.After(now) {
			expired = true
		}
	}
	if !expired {
		return false
	}
	for _, key := range []string{"quotaExhaustedUntil", "rateLimitedUntil", "oauthLockedUntil", "accountLockedUntil", "bannedUntil"} {
		if until, ok := readTimestampField(data, key); ok && until.After(now) {
			return false
		}
	}
	for key := range data {
		if strings.HasPrefix(key, modelLockPrefix) {
			if until, ok := readTimestampField(data, key); ok && until.After(now) {
				return false
			}
		}
	}
	text := connectionLastErrorText(data)
	if providers.LooksLikeQuotaExhausted(text) || providers.LooksLikeRateLimited(text) || isVerificationErrorText(text) {
		return true
	}
	switch code := data["errorCode"].(type) {
	case float64:
		return int(code) == 429
	case string:
		return strings.TrimSpace(code) == "429"
	}
	return false
}

func connectionLastErrorText(data map[string]any) string {
	switch value := data["lastError"].(type) {
	case string:
		return value
	case map[string]any:
		if msg, ok := value["message"].(string); ok {
			return msg
		}
		if errText, ok := value["error"].(string); ok {
			return errText
		}
	}
	return ""
}
