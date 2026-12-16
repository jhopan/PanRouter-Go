package oauth

// Perch PKCE login, ported from `perchai-cli@2.4.150`.
//
// Authorize leg: the CLI does not send the browser to Supabase directly; it
// opens the app's own `/api/perch-terminal/cli-auth/start` endpoint with the
// provider, the loopback redirect and the S256 challenge, and that endpoint
// forwards to Supabase. Token leg: Supabase's PKCE exchange through the app's
// data-edge proxy (`{app}/data-edge/auth/v1/token?grant_type=pkce`), with the
// project's publishable key as both `apikey` and bearer.

import (
	"bytes"
	"context"
	json "encoding/json/v2"
	"io"
	"net/http"
	"net/url"
	"strings"
	"time"

	"panrouter/proxy/internal/handlerutil"
)

var perchPKCEAppURL = "https://app.perchai.app"

func isPerchPKCEProvider(provider string) bool {
	switch strings.ToLower(strings.TrimSpace(provider)) {
	case "perch", "perch-cli":
		return true
	}
	return false
}

// writePerchAuthorize returns the CLI-shaped authorization URL for Google or
// GitHub. The `login` query selects the provider (default google).
func writePerchAuthorize(w http.ResponseWriter, r *http.Request) {
	login := strings.ToLower(strings.TrimSpace(r.URL.Query().Get("login")))
	switch login {
	case "", "google":
		login = "google"
	case "github":
	default:
		handlerutil.WriteJSONError(w, http.StatusBadRequest, "unsupported Perch login (want google|github)")
		return
	}
	redirectURI := callbackRedirectURI(r)
	if !strings.HasPrefix(redirectURI, "http://") && !strings.HasPrefix(redirectURI, "https://") {
		handlerutil.WriteJSONError(w, http.StatusBadRequest, "invalid redirect_uri")
		return
	}
	state := r.URL.Query().Get("state")
	if state == "" {
		state = randomString(32)
	}
	verifier := pkceVerifier()
	challenge := sha256Base64(verifier)
	params := url.Values{
		"provider":              {login},
		"redirect_to":           {redirectURI},
		"code_challenge":        {challenge},
		"code_challenge_method": {"s256"},
		"prompt":                {"select_account"},
	}
	authURL := perchPKCEAppURL + "/api/perch-terminal/cli-auth/start?" + params.Encode()
	handlerutil.WriteJSON(w, http.StatusOK, map[string]any{
		"url":           authURL,
		"authUrl":       authURL,
		"state":         state,
		"login":         login,
		"codeVerifier":  verifier,
		"codeChallenge": challenge,
		"redirectUri":   redirectURI,
		"flowType":      "authorization_code_pkce",
		"provider":      "perch-cli",
	})
}

// exchangePerchCode swaps the authorization code for a Supabase session.
func exchangePerchCode(ctx context.Context, code, verifier string) (*pkceTokens, *exchangeError) {
	anonKey, fail := perchPKCEAnonKey(ctx)
	if fail != nil {
		return nil, fail
	}
	payload, _ := json.Marshal(map[string]string{
		"auth_code":     code,
		"code_verifier": verifier,
	})
	req, err := http.NewRequestWithContext(ctx, http.MethodPost,
		perchPKCEAppURL+"/data-edge/auth/v1/token?grant_type=pkce", bytes.NewReader(payload))
	if err != nil {
		return nil, exchangeFail(http.StatusInternalServerError, "create token request failed")
	}
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("apikey", anonKey)
	req.Header.Set("Authorization", "Bearer "+anonKey)
	req.Header.Set("x-client-info", "supabase-js-node/2.106.0")
	req.Header.Set("x-supabase-api-version", "2024-01-01")
	req.Header.Set("Accept", "*/*")
	req.Header.Set("Accept-Language", "*")
	req.Header.Set("Sec-Fetch-Mode", "cors")
	req.Header.Set("User-Agent", "node")

	client := &http.Client{Timeout: 20 * time.Second}
	resp, err := client.Do(req)
	if err != nil {
		return nil, exchangeFail(http.StatusBadGateway, "perch token exchange failed: %v", err)
	}
	defer resp.Body.Close()
	raw, _ := io.ReadAll(io.LimitReader(resp.Body, 1<<20))
	if resp.StatusCode != http.StatusOK {
		return nil, exchangeFail(http.StatusBadGateway, "perch token exchange returned status %d: %s",
			resp.StatusCode, strings.TrimSpace(string(raw)))
	}
	var wire struct {
		AccessToken  string `json:"access_token"`
		RefreshToken string `json:"refresh_token"`
		ExpiresIn    int    `json:"expires_in"`
		User         struct {
			Email string `json:"email"`
		} `json:"user"`
	}
	if err := json.Unmarshal(raw, &wire); err != nil {
		return nil, exchangeFail(http.StatusBadGateway, "failed to decode perch token response")
	}
	if wire.AccessToken == "" {
		return nil, exchangeFail(http.StatusBadGateway, "missing access_token in perch token response")
	}
	return &pkceTokens{
		AccessToken:  wire.AccessToken,
		RefreshToken: wire.RefreshToken,
		ExpiresIn:    wire.ExpiresIn,
		Email:        wire.User.Email,
	}, nil
}

func perchPKCEAnonKey(ctx context.Context) (string, *exchangeError) {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet,
		perchPKCEAppURL+"/api/perch-terminal/cli-auth/config", nil)
	if err != nil {
		return "", exchangeFail(http.StatusInternalServerError, "create config request failed")
	}
	req.Header.Set("Accept", "application/json")
	client := &http.Client{Timeout: 15 * time.Second}
	resp, err := client.Do(req)
	if err != nil {
		return "", exchangeFail(http.StatusBadGateway, "perch auth config failed: %v", err)
	}
	defer resp.Body.Close()
	raw, _ := io.ReadAll(io.LimitReader(resp.Body, 1<<20))
	if resp.StatusCode != http.StatusOK {
		return "", exchangeFail(http.StatusBadGateway, "perch auth config returned status %d", resp.StatusCode)
	}
	var cfg struct {
		SupabaseAnonKey string `json:"supabaseAnonKey"`
	}
	if err := json.Unmarshal(raw, &cfg); err != nil || cfg.SupabaseAnonKey == "" {
		return "", exchangeFail(http.StatusBadGateway, "perch auth config carried no key")
	}
	return cfg.SupabaseAnonKey, nil
}
