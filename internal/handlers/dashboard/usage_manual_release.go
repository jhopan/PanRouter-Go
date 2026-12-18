package dashboard

import (
	json "encoding/json/v2"
	"io"
	"net/http"
	"strings"
	"time"

	"panrouter/proxy/internal/handlers/chat"
	"panrouter/proxy/internal/handlerutil"
)

// HandleReleaseUsage handles POST /api/usage/{connectionId}/release?kind=...
//
// Unlike check-release this makes NO provider call: it lifts the local block
// directly. Two kinds exist so the operator can release either the quota park
// or the verification gate without refreshing quota:
//   - kind=quota: drop the quota/cache block (Antigravity ag_quota + in-memory
//     rows, Codex/Kiro/MiniMax caches) and the connection's block fields.
//   - kind=verification: drop the Antigravity VALIDATION_REQUIRED /
//     RESTRICTED_AGE flag (memory + KV) and the connection's block fields.
func (h *DashboardHandler) HandleReleaseUsage(w http.ResponseWriter, r *http.Request) {
	connID := getURLParam(r, "connectionId")
	if connID == "" {
		connID = getURLParam(r, "id")
	}
	if connID == "" {
		writePlainError(w, http.StatusNotFound, "Connection not found")
		return
	}
	conn, err := h.Repo.GetProviderConnectionByID(connID)
	if err != nil {
		writePlainError(w, http.StatusInternalServerError, err.Error())
		return
	}
	if conn == nil {
		writePlainError(w, http.StatusNotFound, "Connection not found")
		return
	}

	kind := strings.ToLower(strings.TrimSpace(r.URL.Query().Get("kind")))
	if kind == "" {
		body, _ := io.ReadAll(io.LimitReader(r.Body, 1<<16))
		var req struct {
			Kind string `json:"kind"`
		}
		_ = json.Unmarshal(body, &req)
		kind = strings.ToLower(strings.TrimSpace(req.Kind))
	}
	if kind != "quota" && kind != "verification" {
		writePlainError(w, http.StatusBadRequest, "kind must be quota or verification")
		return
	}

	reason := "Quota block released"
	if kind == "verification" {
		chat.ClearAntigravityIneligible(conn.ID)
		reason = "Verification flag released"
	} else {
		switch conn.Provider {
		case "antigravity":
			chat.ClearAntigravityConnectionQuota(conn.ID)
		case "codex":
			chat.ClearCodexQuotaBlock(conn.ID)
		case "kiro":
			chat.ClearKiroCap(conn.ID)
		case "minimax-code", "minimax-code-global":
			chat.ClearMiniMaxCap(conn.ID)
		}
	}
	if err := h.Repo.ReleaseConnectionBlocks(conn.ID); err != nil {
		writePlainError(w, http.StatusInternalServerError, "Release failed: "+err.Error())
		return
	}
	// Releasing the quota block must not hide a still-live verification flag:
	// the selector would keep skipping the account while the row looked active.
	if kind == "quota" && conn.Provider == "antigravity" {
		if info := chat.GetAntigravityIneligibility(conn.ID); info != nil && info.ReasonCode != "" {
			_ = h.Repo.MarkConnectionVerificationRequired(conn.ID, info.ReasonCode,
				"Verification required ("+info.ReasonCode+")", info.ValidationURL,
				time.Now().UTC().Add(24*time.Hour))
		}
	}
	handlerutil.WriteJSON(w, http.StatusOK, map[string]any{
		"released": true,
		"reason":   reason,
	})
}
