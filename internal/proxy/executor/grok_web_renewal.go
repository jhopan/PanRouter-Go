package executor

import (
	"context"
	json "encoding/json/v2"
	"errors"
	"fmt"
	"time"

	"panrouter/proxy/internal/browserlogin"
	"panrouter/proxy/internal/db"
	"panrouter/proxy/internal/log"
	"panrouter/proxy/internal/models"
)

// The renewal of a Grok Web credential.
//
// grok.com's session is a browser cookie (`sso` plus its paired `sso-rw` and
// the Cloudflare clearance). There is no refresh token and no rotation
// endpoint the client can call, so the renewal opens a throwaway browser,
// waits for a sign-in, reads the cookies out of it, and stores them on the
// row. The operator is in the loop because a sign-in needs a human.
const grokRenewalTimeout = 4 * time.Minute

// GrokRenewalOutcome is what one renewal produced.
type GrokRenewalOutcome struct {
	Renewed bool
	Cookie  string
}

var grokRenewalOpen = browserlogin.RunGrok

var grokRenewalConn = func(repo *db.Repo, id string) (*models.ProviderConnection, error) {
	return repo.GetProviderConnectionByID(id)
}

// RenewGrokCredential renews one grok-web connection's cookie and stores the
// result on the row.
func RenewGrokCredential(ctx context.Context, repo *db.Repo, connectionID string) (*GrokRenewalOutcome, error) {
	if repo == nil {
		return nil, errors.New("renew the Grok credential: no database")
	}
	conn, err := grokRenewalConn(repo, connectionID)
	if err != nil {
		return nil, fmt.Errorf("renew the Grok credential: read the connection: %w", err)
	}
	if conn == nil {
		return nil, fmt.Errorf("renew the Grok credential: no connection %q", connectionID)
	}
	if conn.Provider != "grok-web" {
		return nil, fmt.Errorf("renew the Grok credential: %q is a %q connection", connectionID, conn.Provider)
	}

	renewCtx, cancel := context.WithTimeout(ctx, grokRenewalTimeout)
	defer cancel()

	result, err := grokRenewalOpen(renewCtx)
	if err != nil {
		return nil, fmt.Errorf("renew the Grok credential: %w", err)
	}
	if result == nil || result.CookieHeader == "" {
		return nil, errors.New("renew the Grok credential: the browser produced no session cookie")
	}

	raw := map[string]any{}
	if conn.Data != "" {
		if err := json.Unmarshal([]byte(conn.Data), &raw); err != nil {
			return nil, fmt.Errorf("renew the Grok credential: read the connection's data: %w", err)
		}
	}
	if raw == nil {
		raw = map[string]any{}
	}
	raw["apiKey"] = result.CookieHeader
	encoded, err := json.Marshal(raw)
	if err != nil {
		return nil, fmt.Errorf("renew the Grok credential: encode the new credential: %w", err)
	}
	if err := repo.UpdateConnectionData(conn.ID, string(encoded)); err != nil {
		return nil, fmt.Errorf("renew the Grok credential: store the new credential: %w", err)
	}
	if err := repo.ClearConnectionRateLimit(conn.ID); err != nil {
		return nil, fmt.Errorf("renew the Grok credential: clear the old cooldown: %w", err)
	}
	if err := repo.ClearConnectionModelLocks(ctx, conn.ID); err != nil {
		return nil, fmt.Errorf("renew the Grok credential: clear the old model locks: %w", err)
	}
	log.Info("grok-web", "renewed the credential", "conn", connectionID)
	return &GrokRenewalOutcome{Renewed: true, Cookie: result.CookieHeader}, nil
}
