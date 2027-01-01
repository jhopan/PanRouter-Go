package db

import (
	json "encoding/json/v2"
	"time"

	"panrouter/proxy/internal/models"
)

// AgnesAccountBlockSize is the number of consecutive Agnes accounts that share
// one WARP relay: priority 1-5 -> relay pool 1, 6-10 -> pool 2, repeating.
const AgnesAccountBlockSize = 5

// ConnectionPinnedProxyPoolID returns the proxy pool id explicitly bound to a
// connection data payload (top-level proxyPoolId or providerSpecificData's),
// ignoring the "__none__" sentinel.
func ConnectionPinnedProxyPoolID(data string) string {
	if data == "" {
		return ""
	}
	var parsed struct {
		ProxyPoolID          string         `json:"proxyPoolId"`
		ProviderSpecificData map[string]any `json:"providerSpecificData"`
	}
	if err := json.Unmarshal([]byte(data), &parsed); err != nil {
		return ""
	}
	if parsed.ProxyPoolID != "" && parsed.ProxyPoolID != "__none__" {
		return parsed.ProxyPoolID
	}
	if parsed.ProviderSpecificData != nil {
		if id, ok := parsed.ProviderSpecificData["proxyPoolId"].(string); ok && id != "" && id != "__none__" {
			return id
		}
	}
	return ""
}

// AgnesBlockPoolMap assigns active, non-banned, unpinned Agnes connections to
// Agnes-scoped proxy pools in contiguous 5-account blocks (AAAAA BBBBB ...)
// derived from each connection's priority number (priority 1-5 -> pool 1,
// 6-10 -> pool 2, 11-15 -> pool 1, ...). Connections without a priority fall
// back to their sequential position in DB priority order.
//
// It lives here rather than in the chat handler because the dashboard shows the
// same assignment on each account row; one function keeps the badge and the
// actual egress from disagreeing.
func AgnesBlockPoolMap(scopedPools []string, conns []*models.ProviderConnection, now time.Time) map[string]string {
	if len(scopedPools) == 0 || len(conns) == 0 {
		return nil
	}
	out := make(map[string]string, len(conns))
	fallbackIdx := 0
	for _, c := range conns {
		if c == nil || c.IsActive != 1 {
			continue
		}
		if _, _, banned := ConnectionBannedUntilAt(c.Data, now); banned {
			continue
		}
		if ConnectionPinnedProxyPoolID(c.Data) != "" {
			continue
		}
		blockIdx := fallbackIdx
		if c.Priority != nil && *c.Priority > 0 {
			blockIdx = (*c.Priority - 1) / AgnesAccountBlockSize
		}
		out[c.ID] = scopedPools[blockIdx%len(scopedPools)]
		fallbackIdx++
	}
	return out
}
