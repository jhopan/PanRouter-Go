package oauth

// Perch hosted-model session refresh.
//
// Perch signs its users in through Supabase, but the CLI talks to a data-edge
// proxy on the app host (`{app}/data-edge/auth/v1/token`) with the project's
// publishable key as both `apikey` and bearer. The spec is the shipped
// `perchai-cli@2.4.150` bundle plus a mitmproxy capture of a real refresh.

import (
	"bytes"
	"context"
	json "encoding/json/v2"
	"fmt"
	"io"
	"net/http"
	"strings"
	"time"
)

var perchAppURL = "https://app.perchai.app"

func init() {
	Register("perch", refreshPerch)
	Register("perch-cli", refreshPerch)
}

func perchAppBase(psd map[string]string) string {
	if psd != nil {
		if v := strings.TrimSpace(psd["appUrl"]); v != "" {
			return strings.TrimRight(v, "/")
		}
	}
	return perchAppURL
}

func perchAuthConfig(ctx context.Context, client *http.Client, appURL string) (string, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, appURL+"/api/perch-terminal/cli-auth/config", nil)
	if err != nil {
		return "", err
	}
	req.Header.Set("Accept", "application/json")
	resp, err := client.Do(req)
	if err != nil {
		return "", fmt.Errorf("perch auth config: %w", err)
	}
	defer resp.Body.Close()
	raw, _ := io.ReadAll(io.LimitReader(resp.Body, 1<<20))
	if resp.StatusCode != http.StatusOK {
		return "", fmt.Errorf("perch auth config: status %d", resp.StatusCode)
	}
	var cfg struct {
		SupabaseAnonKey string `json:"supabaseAnonKey"`
	}
	if err := json.Unmarshal(raw, &cfg); err != nil || cfg.SupabaseAnonKey == "" {
		return "", fmt.Errorf("perch auth config: no anon key")
	}
	return cfg.SupabaseAnonKey, nil
}

func refreshPerch(ctx context.Context, p *Params) (*TokenResult, error) {
	if strings.TrimSpace(p.RefreshToken) == "" {
		return nil, fmt.Errorf("perch: no refresh token")
	}
	client := p.Client
	if client == nil {
		client = &http.Client{Timeout: 20 * time.Second}
	}
	appURL := perchAppBase(p.ProviderSpecificData)
	anonKey, err := perchAuthConfig(ctx, client, appURL)
	if err != nil {
		return nil, err
	}
	payload, _ := json.Marshal(map[string]string{"refresh_token": p.RefreshToken})
	req, err := http.NewRequestWithContext(ctx, http.MethodPost,
		appURL+"/data-edge/auth/v1/token?grant_type=refresh_token", bytes.NewReader(payload))
	if err != nil {
		return nil, err
	}
	req.Header.Set("Content-Type", "application/json;charset=UTF-8")
	req.Header.Set("apikey", anonKey)
	req.Header.Set("Authorization", "Bearer "+anonKey)
	req.Header.Set("x-client-info", "supabase-js-node/2.106.0")
	req.Header.Set("x-supabase-api-version", "2024-01-01")
	req.Header.Set("Accept", "*/*")
	req.Header.Set("Accept-Language", "*")
	req.Header.Set("Sec-Fetch-Mode", "cors")
	req.Header.Set("User-Agent", "node")
	resp, err := client.Do(req)
	if err != nil {
		return nil, fmt.Errorf("perch refresh: %w", err)
	}
	defer resp.Body.Close()
	raw, _ := io.ReadAll(io.LimitReader(resp.Body, 1<<20))
	if resp.StatusCode != http.StatusOK {
		return nil, fmt.Errorf("perch refresh: status %d: %s", resp.StatusCode, strings.TrimSpace(string(raw)))
	}
	var out struct {
		AccessToken  string `json:"access_token"`
		RefreshToken string `json:"refresh_token"`
		ExpiresIn    int    `json:"expires_in"`
	}
	if err := json.Unmarshal(raw, &out); err != nil || out.AccessToken == "" {
		return nil, fmt.Errorf("perch refresh: no access token")
	}
	return &TokenResult{
		AccessToken:  out.AccessToken,
		RefreshToken: out.RefreshToken,
		ExpiresIn:    out.ExpiresIn,
	}, nil
}
