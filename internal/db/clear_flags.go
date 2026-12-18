package db

import (
	"context"
	"encoding/json"
	"fmt"
	"strings"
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
