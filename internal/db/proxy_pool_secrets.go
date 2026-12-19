package db

import (
	"fmt"
	"strings"
)

// proxyPoolSecretColumns are the sealed columns holding a proxy pool's relay
// auth token. They are additive so existing databases keep working.
var proxyPoolSecretColumns = [][2]string{
	{"relayTokenWrappedDEK", "TEXT DEFAULT ''"},
	{"relayTokenCiphertext", "TEXT DEFAULT ''"},
}

// ensureProxyPoolSecretColumns adds the sealed-token columns when an older
// database (or a narrow test fixture) does not have them yet.
func (r *Repo) ensureProxyPoolSecretColumns() error {
	for _, col := range proxyPoolSecretColumns {
		if err := addColumnIfMissing(r.db, "proxyPools", col[0], col[1]); err != nil {
			return fmt.Errorf("proxy pool secret columns: %w", err)
		}
	}
	return nil
}

// sealProxyPoolToken returns the sealed pair when the vault is enabled, or the
// plaintext fallback (legacy field) when no master key is configured — the
// same fail-open storage model providerConnections uses.
func (r *Repo) sealProxyPoolToken(token string) (wrapped, ciphertext, plaintext string, err error) {
	token = strings.TrimSpace(token)
	if token == "" {
		return "", "", "", nil
	}
	if v := r.Vault(); v != nil && v.Enabled() {
		wrapped, ciphertext, err = v.Seal(token)
		if err != nil {
			return "", "", "", fmt.Errorf("seal proxy pool token: %w", err)
		}
		return wrapped, ciphertext, "", nil
	}
	return "", "", token, nil
}

// proxyPoolSecretPair reads one pool's sealed token columns. A fixture without
// the additive columns returns empty rather than failing the pool read.
func (r *Repo) proxyPoolSecretPair(id string) (wrapped, ciphertext string) {
	err := r.db.QueryRow(
		`SELECT relayTokenWrappedDEK, relayTokenCiphertext FROM proxyPools WHERE id = ?`, id,
	).Scan(&wrapped, &ciphertext)
	if err != nil {
		return "", ""
	}
	return wrapped, ciphertext
}

// openProxyPoolToken resolves a pool's runtime token from the sealed columns
// or, for a vault-less install, the legacy plaintext data field.
func (r *Repo) openProxyPoolToken(raw map[string]any, wrapped, ciphertext string) string {
	if ciphertext != "" {
		if v := r.Vault(); v != nil && v.Enabled() {
			if token, err := v.Open(wrapped, ciphertext); err == nil {
				return token
			}
		}
	}
	if token, ok := raw["relayToken"].(string); ok {
		return strings.TrimSpace(token)
	}
	return ""
}

// redactProxyPoolMap strips any token material from a pool payload and exposes
// only whether a token is configured, so list responses can render the saved
// state without ever returning the secret.
func redactProxyPoolMap(pool map[string]any) {
	hasToken := false
	if token, ok := pool["relayToken"].(string); ok && strings.TrimSpace(token) != "" {
		hasToken = true
	}
	if flag, ok := pool["hasRelayToken"].(bool); ok && flag {
		hasToken = true
	}
	delete(pool, "relayToken")
	delete(pool, "relayTokenWrappedDEK")
	delete(pool, "relayTokenCiphertext")
	pool["hasRelayToken"] = hasToken
}
