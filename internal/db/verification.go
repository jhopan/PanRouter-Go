package db

import (
	"encoding/json"
	"fmt"
	"strings"
	"time"
)

// MarkConnectionVerificationRequired marks an Antigravity connection as blocked
// by Google's browser-verification gate (VALIDATION_REQUIRED / RESTRICTED_AGE)
// so the dashboard's Error tab shows it without waiting for a quota refresh.
func (r *Repo) MarkConnectionVerificationRequired(connID, reason, message, validationURL string, until time.Time) error {
	if connID == "" {
		return nil
	}
	reason = strings.TrimSpace(reason)
	if reason == "" {
		reason = "VALIDATION_REQUIRED"
	}
	message = strings.TrimSpace(message)
	if message == "" {
		message = "Verification required (" + reason + ")"
	}
	now := time.Now().UTC()
	stamp := now.Format(time.RFC3339)

	var rawData string
	if err := r.db.QueryRow("SELECT data FROM providerConnections WHERE id = ?", connID).Scan(&rawData); err != nil {
		return fmt.Errorf("mark verification required %s: %w", connID, err)
	}
	data := map[string]any{}
	if strings.TrimSpace(rawData) != "" {
		if err := json.Unmarshal([]byte(rawData), &data); err != nil {
			return fmt.Errorf("mark verification required %s: %w", connID, err)
		}
	}
	lastError, err := json.Marshal(map[string]any{
		"status":    403,
		"message":   message,
		"timestamp": stamp,
	})
	if err != nil {
		return fmt.Errorf("mark verification required %s: %w", connID, err)
	}
	data["testStatus"] = "error"
	data["status"] = "error"
	data["errorCode"] = 403
	data["lastError"] = json.RawMessage(lastError)
	data["lastErrorAt"] = stamp
	if !until.IsZero() {
		data["rateLimitedUntil"] = until.UTC().Format(time.RFC3339)
	}
	psd, _ := data["providerSpecificData"].(map[string]any)
	if psd == nil {
		psd = map[string]any{}
	}
	psd["verificationReason"] = reason
	if strings.TrimSpace(validationURL) != "" {
		psd["verificationUrl"] = strings.TrimSpace(validationURL)
	}
	data["providerSpecificData"] = psd

	encoded, err := json.Marshal(data)
	if err != nil {
		return fmt.Errorf("mark verification required %s: %w", connID, err)
	}
	if _, err := r.db.Exec(
		"UPDATE providerConnections SET data = ?, updatedAt = ? WHERE id = ?",
		string(encoded), nowUTC(), connID,
	); err != nil {
		return fmt.Errorf("mark verification required %s: %w", connID, err)
	}
	return nil
}
