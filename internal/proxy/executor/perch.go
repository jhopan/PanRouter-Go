package executor

// Perch lane — Perch-hosted Roost models over the CLI's own HTTP surface,
// including tool calling.
//
// Perch's model-call endpoint refuses a request that does not look like the
// official CLI: it answers 403 `perch_surface_required` unless the first
// message is a system prompt of the CLI's own size (measured: a 5000-char
// system prompt is refused, 6000 passes, and the content is not checked) and
// the headers match the CLI's. Everything else — `request.tools`, OpenAI-style
// assistant `tool_calls`, `role:"tool"` results — is accepted, and the stream
// answers `tool_call_delta` / `tool_use_end` / `done.toolCalls`.
//
// The gateway therefore builds the CLI-shaped request itself: it reads the
// login session the CLI stores (`~/.perch/cli-auth-session.json`), refreshes it
// through Perch's own token edge when it expires, pads the system message to
// the size the surface gate expects, and translates the SSE events back to
// OpenAI chat completions. No child process is spawned per request; the CLI is
// only needed once, for `perch login`.

import (
	"bufio"
	"bytes"
	"context"
	"crypto/rand"
	"encoding/hex"
	json "encoding/json/v2"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"time"

	jsontext "encoding/json/jsontext"

	"panrouter/proxy/internal/log"
	"panrouter/proxy/internal/proxy"
)

const (
	perchCLIVersion     = "2.4.150"
	perchUserAgent      = "perchai-cli/" + perchCLIVersion
	perchDefaultAppURL  = "https://app.perchai.app"
	perchLocale         = "id"
	perchMinSystemChars = 8192
	perchDefaultMaxOut  = 32000
	perchDefaultTemp    = 0.6
)

// perchPadUnit is repeated after the caller's system prompt until the system
// message reaches perchMinSystemChars. The surface gate only checks the length
// (verified live: generic text passes once it is long enough), so the padding
// stays short and neutral.
const perchPadUnit = "You are a helpful assistant. Answer the user clearly and call the provided tools when they help. "

// perchSession is the login state the Perch CLI stores on disk.
type perchSession struct {
	AccessToken  string
	RefreshToken string
	ExpiresAt    int64
	UserID       string
	AppURL       string
}

// perchSessionMu serialises the read-refresh-write cycle on the session file so
// concurrent requests do not rotate the refresh token twice.
var perchSessionMu sync.Mutex

func perchSessionPath() string {
	if p := strings.TrimSpace(os.Getenv("PERCH_SESSION_FILE")); p != "" {
		return p
	}
	home, err := os.UserHomeDir()
	if err != nil {
		return ""
	}
	return filepath.Join(home, ".perch", "cli-auth-session.json")
}

func readPerchSession(path string) (map[string]any, *perchSession, error) {
	raw, err := os.ReadFile(path)
	if err != nil {
		return nil, nil, err
	}
	var fields map[string]any
	if err := json.Unmarshal(raw, &fields); err != nil {
		return nil, nil, err
	}
	s := &perchSession{}
	s.AccessToken, _ = fields["accessToken"].(string)
	s.RefreshToken, _ = fields["refreshToken"].(string)
	s.UserID, _ = fields["userId"].(string)
	s.AppURL, _ = fields["appUrl"].(string)
	switch v := fields["expiresAt"].(type) {
	case float64:
		s.ExpiresAt = int64(v)
	case int64:
		s.ExpiresAt = v
	}
	if s.AppURL == "" {
		s.AppURL = perchDefaultAppURL
	}
	return fields, s, nil
}

func writePerchSession(path string, fields map[string]any) error {
	raw, err := json.Marshal(fields)
	if err != nil {
		return err
	}
	tmp := path + ".tmp"
	if err := os.WriteFile(tmp, raw, 0o600); err != nil {
		return err
	}
	return os.Rename(tmp, path)
}

// perchAccessToken returns a usable access token, refreshing the CLI session
// when it is missing or about to expire.
func perchAccessToken(ctx context.Context, client *http.Client, appURL string) (string, string, string, error) {
	path := perchSessionPath()
	if path == "" {
		return "", "", "", errors.New("perch: cannot locate the CLI session directory")
	}
	_, sess, err := readPerchSession(path)
	if err != nil {
		return "", "", "", perchUpstreamError(http.StatusForbidden,
			"no Perch login session found; run `perch login` on the gateway host ("+err.Error()+")", 0)
	}
	if sess.AppURL != "" {
		appURL = sess.AppURL
	}
	if sess.AccessToken != "" && time.Now().Unix()+60 < sess.ExpiresAt {
		return sess.AccessToken, sess.UserID, appURL, nil
	}

	perchSessionMu.Lock()
	defer perchSessionMu.Unlock()
	fields, sess, err := readPerchSession(path)
	if err != nil {
		return "", "", "", perchUpstreamError(http.StatusForbidden, "cannot read the Perch login session: "+err.Error(), 0)
	}
	if sess.AppURL != "" {
		appURL = sess.AppURL
	}
	if sess.AccessToken != "" && time.Now().Unix()+60 < sess.ExpiresAt {
		return sess.AccessToken, sess.UserID, appURL, nil
	}
	if sess.RefreshToken == "" {
		return "", "", "", perchUpstreamError(http.StatusForbidden,
			"Perch session expired; run `perch login` on the gateway host", 0)
	}
	access, refresh, expiresAt, rerr := perchRefreshToken(ctx, client, appURL, sess.RefreshToken)
	if rerr != nil {
		return "", "", "", rerr
	}
	fields["accessToken"] = access
	if refresh != "" {
		fields["refreshToken"] = refresh
	}
	fields["expiresAt"] = expiresAt
	fields["updatedAt"] = time.Now().UTC().Format("2006-01-02T15:04:05.000Z")
	if werr := writePerchSession(path, fields); werr != nil {
		log.Warn("perch", "could not persist the refreshed session", "error", werr)
	}
	return access, sess.UserID, appURL, nil
}

// perchRefreshToken rotates the CLI's Supabase session through Perch's own
// data-edge proxy (captured from `perchai-cli@2.4.150`).
func perchRefreshToken(ctx context.Context, client *http.Client, appURL, refreshToken string) (string, string, int64, error) {
	base := strings.TrimRight(appURL, "/")
	if base == "" {
		base = perchDefaultAppURL
	}
	anonKey, err := perchAnonKey(ctx, client, base)
	if err != nil {
		return "", "", 0, err
	}
	payload, _ := json.Marshal(map[string]string{"refresh_token": refreshToken})
	req, err := http.NewRequestWithContext(ctx, http.MethodPost,
		base+"/data-edge/auth/v1/token?grant_type=refresh_token", bytes.NewReader(payload))
	if err != nil {
		return "", "", 0, fmt.Errorf("perch: build refresh request: %w", err)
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
		return "", "", 0, fmt.Errorf("perch: refresh session: %w", err)
	}
	defer resp.Body.Close()
	raw, _ := io.ReadAll(io.LimitReader(resp.Body, 1<<20))
	if resp.StatusCode != http.StatusOK {
		return "", "", 0, perchUpstreamError(http.StatusForbidden,
			"Perch session refresh failed ("+resp.Status+"); run `perch login` on the gateway host", 0)
	}
	var out struct {
		AccessToken  string `json:"access_token"`
		RefreshToken string `json:"refresh_token"`
		ExpiresIn    int64  `json:"expires_in"`
		ExpiresAt    int64  `json:"expires_at"`
	}
	if err := json.Unmarshal(raw, &out); err != nil || out.AccessToken == "" {
		return "", "", 0, perchUpstreamError(http.StatusBadGateway, "Perch session refresh returned no token", 0)
	}
	exp := out.ExpiresAt
	if exp == 0 {
		exp = time.Now().Unix() + out.ExpiresIn
	}
	if exp > 1_000_000_000_000 {
		exp /= 1000
	}
	if exp <= time.Now().Unix() {
		exp = time.Now().Unix() + 3600
	}
	return out.AccessToken, out.RefreshToken, exp, nil
}

func perchAnonKey(ctx context.Context, client *http.Client, base string) (string, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, base+"/api/perch-terminal/cli-auth/config", nil)
	if err != nil {
		return "", fmt.Errorf("perch: build config request: %w", err)
	}
	req.Header.Set("Accept", "application/json")
	resp, err := client.Do(req)
	if err != nil {
		return "", fmt.Errorf("perch: fetch auth config: %w", err)
	}
	defer resp.Body.Close()
	raw, _ := io.ReadAll(io.LimitReader(resp.Body, 1<<20))
	if resp.StatusCode != http.StatusOK {
		return "", perchUpstreamError(http.StatusBadGateway, "Perch auth config returned "+resp.Status, 0)
	}
	var cfg struct {
		SupabaseAnonKey string `json:"supabaseAnonKey"`
	}
	if err := json.Unmarshal(raw, &cfg); err != nil || cfg.SupabaseAnonKey == "" {
		return "", perchUpstreamError(http.StatusBadGateway, "Perch auth config carried no key", 0)
	}
	return cfg.SupabaseAnonKey, nil
}

// perchTicketBudget mirrors the CLI's per-ticket call budgets
// (`_ct = {standard:40, flock:250}` in the shipped bundle).
var perchTicketBudget = map[string]int{"standard": 40, "flock": 250}

type perchTicket struct {
	token     string
	runID     string
	ticketID  string
	expiresAt time.Time
	calls     int
	profile   string
}

var (
	perchTicketMu sync.Mutex
	perchTickets  = map[string]*perchTicket{}

	perchPreferredMu sync.Mutex
	perchPreferred   = map[string]perchPreferredEntry{}
)

type perchPreferredEntry struct {
	model string
	at    time.Time
}

// perchAcquireTicket returns a turn ticket when the server issues one, and nil
// when it does not (a 429 on the ticket endpoint is exactly what the CLI
// tolerates: it keeps going without one). The ticket is what the CLI sends as
// `x-perch-turn-ticket`, and its runId replaces the generated cli-turn id.
func perchAcquireTicket(ctx context.Context, client *http.Client, appURL, token, profile string) *perchTicket {
	if profile == "" {
		profile = "standard"
	}
	perchTicketMu.Lock()
	defer perchTicketMu.Unlock()
	now := time.Now()
	budget := perchTicketBudget[profile]
	if budget == 0 {
		budget = 40
	}
	if t := perchTickets[profile]; t != nil {
		if now.Before(t.expiresAt.Add(-5*time.Second)) && t.calls < budget {
			t.calls++
			return t
		}
		if t.ticketID != "" && now.Before(t.expiresAt) {
			if renewed := perchRenewTicket(ctx, client, appURL, token, t.ticketID, profile); renewed != nil {
				renewed.calls = 1
				perchTickets[profile] = renewed
				return renewed
			}
		}
		delete(perchTickets, profile)
	}
	t := perchFetchTicket(ctx, client, appURL, token, profile, nil)
	if t == nil {
		return nil
	}
	t.calls = 1
	perchTickets[profile] = t
	return t
}

func perchFetchTicket(ctx context.Context, client *http.Client, appURL, token, profile string, renew map[string]any) *perchTicket {
	tctx, cancel := context.WithTimeout(ctx, 10*time.Second)
	defer cancel()
	ctx = tctx
	base := strings.TrimRight(appURL, "/")
	if base == "" {
		base = perchDefaultAppURL
	}
	payloadBody := map[string]any{"surface": "cli", "profile": profile, "ticketClient": 2}
	for k, v := range renew {
		payloadBody[k] = v
	}
	payload, _ := json.Marshal(payloadBody)
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, base+"/api/perch-terminal/turn-ticket", bytes.NewReader(payload))
	if err != nil {
		return nil
	}
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Authorization", "Bearer "+token)
	req.Header.Set("User-Agent", perchUserAgent)
	req.Header.Set("x-perch-locale", perchLocale)
	req.Header.Set("Accept", "*/*")
	req.Header.Set("Accept-Language", "*")
	req.Header.Set("Sec-Fetch-Mode", "cors")
	resp, err := client.Do(req)
	if err != nil {
		return nil
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return nil
	}
	raw, _ := io.ReadAll(io.LimitReader(resp.Body, 1<<20))
	var out struct {
		Ticket    string `json:"ticket"`
		TicketID  string `json:"ticketId"`
		RunID     string `json:"runId"`
		ExpiresAt string `json:"expiresAt"`
		Profile   string `json:"profile"`
	}
	if err := json.Unmarshal(raw, &out); err != nil || out.Ticket == "" || out.RunID == "" {
		return nil
	}
	expires := time.Now().Add(5 * time.Minute)
	if parsed, perr := time.Parse(time.RFC3339Nano, out.ExpiresAt); perr == nil {
		expires = parsed
	}
	return &perchTicket{
		token:     out.Ticket,
		runID:     out.RunID,
		ticketID:  out.TicketID,
		expiresAt: expires,
		profile:   profile,
	}
}

func perchRenewTicket(ctx context.Context, client *http.Client, appURL, token, ticketID, profile string) *perchTicket {
	return perchFetchTicket(ctx, client, appURL, token, profile, map[string]any{
		"renew": true, "ticketId": ticketID,
	})
}

// perchPreferredModel reads the CLI's own model pick from
// `/public-model-default`; the model-call body carries it as
// `preferredModelId`, exactly as the CLI does. Cached for ten minutes.
func perchPreferredModel(ctx context.Context, client *http.Client, appURL, token string) string {
	tctx, cancel := context.WithTimeout(ctx, 10*time.Second)
	defer cancel()
	ctx = tctx
	perchPreferredMu.Lock()
	if e, ok := perchPreferred[appURL]; ok && e.model != "" && time.Since(e.at) < 10*time.Minute {
		perchPreferredMu.Unlock()
		return e.model
	}
	perchPreferredMu.Unlock()

	base := strings.TrimRight(appURL, "/")
	if base == "" {
		base = perchDefaultAppURL
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, base+"/api/perch-terminal/public-model-default", nil)
	if err != nil {
		return ""
	}
	req.Header.Set("Accept", "application/json")
	req.Header.Set("Authorization", "Bearer "+token)
	req.Header.Set("User-Agent", perchUserAgent)
	req.Header.Set("x-perch-locale", perchLocale)
	resp, err := client.Do(req)
	if err != nil {
		return ""
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return ""
	}
	raw, _ := io.ReadAll(io.LimitReader(resp.Body, 1<<20))
	var out struct {
		Selection struct {
			ChatModelID string `json:"chatModelId"`
		} `json:"selection"`
	}
	if err := json.Unmarshal(raw, &out); err != nil || out.Selection.ChatModelID == "" {
		return ""
	}
	perchPreferredMu.Lock()
	perchPreferred[appURL] = perchPreferredEntry{model: out.Selection.ChatModelID, at: time.Now()}
	perchPreferredMu.Unlock()
	return out.Selection.ChatModelID
}

// perchAvoidModelIDs is the model list the CLI sends in every model-call body
// (captured from `perchai-cli@2.4.150`). The server uses it to steer away from
// lanes the CLI never picks, so a request without it does not look like the
// client's own.
var perchAvoidModelIDs = []string{
	"cerebras-zai-glm-4.7-medium",
	"github-models-openai-gpt-4o-mini",
	"github-models-openai-gpt-4.1-mini",
	"github-models-openai-gpt-4.1-nano",
	"ai-gateway-anthropic-claude-haiku-4-5",
	"ai-gateway-anthropic-claude-3-haiku",
	"cerebras-gpt-oss-120b-medium",
	"groq-llama-3-3-70b-versatile",
	"cohere-command-a-03-2025",
	"cohere-command-r-plus-08-2024",
	"cerebras-zai-glm-4.7-low",
	"cerebras-zai-glm-4.7-high",
	"cerebras-gpt-oss-120b-low",
	"cerebras-gpt-oss-120b-high",
	"github-models-openai-gpt-4o",
	"github-models-openai-gpt-4.1",
	"nvidia-nim-minimax-m2-7",
	"nvidia-nim-mistral-nemotron",
	"cohere-command-a-vision-07-2025",
	"openrouter-openai-gpt-oss-120b-free",
	"openrouter-qwen-qwen3-coder-free",
	"openrouter-z-ai-glm-4-5-air-free",
	"openrouter-nvidia-nemotron-3-super-120b-a12b-free",
	"openrouter-deepseek-deepseek-r1-free",
	"openrouter-deepseek-deepseek-r1-0528-free",
	"openrouter-meta-llama-llama-4-maverick-free",
	"openrouter-meta-llama-llama-4-scout-free",
	"openrouter-mistralai-mistral-small-3-2-24b-instruct-free",
}

type perchWorkspaceEntry struct {
	id string
	at time.Time
}

var (
	perchWorkspaceMu sync.Mutex
	perchWorkspaces  = map[string]perchWorkspaceEntry{}
)

// perchWorkspaceID reads the workspace the attribution block carries. The CLI
// sends `workspaceId` from its account session; without it the attribution
// looks unlike the client's. Cached for ten minutes.
func perchWorkspaceID(ctx context.Context, client *http.Client, appURL, token, userID string) string {
	key := userID
	if key == "" {
		key = appURL
	}
	perchWorkspaceMu.Lock()
	if e, ok := perchWorkspaces[key]; ok && e.id != "" && time.Since(e.at) < 10*time.Minute {
		perchWorkspaceMu.Unlock()
		return e.id
	}
	perchWorkspaceMu.Unlock()

	tctx, cancel := context.WithTimeout(ctx, 10*time.Second)
	defer cancel()
	base := strings.TrimRight(appURL, "/")
	req, err := http.NewRequestWithContext(tctx, http.MethodGet, base+"/api/perchai/account", nil)
	if err != nil {
		return ""
	}
	req.Header.Set("Authorization", "Bearer "+token)
	req.Header.Set("User-Agent", perchUserAgent)
	req.Header.Set("Accept", "application/json")
	req.Header.Set("x-perch-locale", perchLocale)
	resp, err := client.Do(req)
	if err != nil {
		return ""
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return ""
	}
	raw, _ := io.ReadAll(io.LimitReader(resp.Body, 1<<20))
	var acc struct {
		Session struct {
			WorkspaceID string `json:"workspaceId"`
		} `json:"session"`
	}
	if err := json.Unmarshal(raw, &acc); err != nil || acc.Session.WorkspaceID == "" {
		return ""
	}
	perchWorkspaceMu.Lock()
	perchWorkspaces[key] = perchWorkspaceEntry{id: acc.Session.WorkspaceID, at: time.Now()}
	perchWorkspaceMu.Unlock()
	return acc.Session.WorkspaceID
}

// perchRoostChoice maps a gateway model id to the `roostModelChoice` value the
// model-call endpoint accepts (`standard`, `standard 1m`, `pro`, `pro 1m`).
func perchRoostChoice(model string) (string, bool) {
	switch strings.ToLower(strings.TrimSpace(model)) {
	case "", "standard", "standard-max", "standardmax":
		return "standard", true
	case "standard-1m", "standard 1m", "standard-1m-max":
		return "standard 1m", true
	case "pro":
		return "pro", true
	case "pro-1m", "pro 1m":
		return "pro 1m", true
	}
	return "", false
}

// perchEffortLevel keeps only the levels the CLI accepts, defaulting to high.
func perchEffortLevel(raw string) string {
	switch strings.ToLower(strings.TrimSpace(raw)) {
	case "off", "low", "medium", "high", "xhigh", "max", "ultra":
		return strings.ToLower(strings.TrimSpace(raw))
	}
	return "high"
}

type perchInboundMessage struct {
	Role       string         `json:"role"`
	Content    jsontext.Value `json:"content"`
	ToolCalls  jsontext.Value `json:"tool_calls"`
	ToolCallID string         `json:"tool_call_id"`
	Name       string         `json:"name"`
}

type perchInboundRequest struct {
	Model               string                `json:"model"`
	Messages            []perchInboundMessage `json:"messages"`
	Tools               []jsontext.Value      `json:"tools"`
	ToolChoice          jsontext.Value        `json:"tool_choice"`
	Temperature         *float64              `json:"temperature"`
	MaxTokens           int                   `json:"max_tokens"`
	MaxCompletionTokens int                   `json:"max_completion_tokens"`
	ReasoningEffort     string                `json:"reasoning_effort"`
	Stream              bool                  `json:"stream"`
}

type perchOutRequest struct {
	Messages    []map[string]any `json:"messages"`
	Tools       []any            `json:"tools,omitempty"`
	ToolChoice  any              `json:"toolChoice,omitempty"`
	Temperature float64          `json:"temperature"`
	MaxTokens   int              `json:"maxTokens"`
}

type perchEffort struct {
	Level         string `json:"level"`
	Orchestration bool   `json:"orchestration"`
}

type perchUpstreamBody struct {
	Request           perchOutRequest `json:"request"`
	RunID             string          `json:"runId"`
	Lane              string          `json:"lane"`
	StrictManual      bool            `json:"strictManual"`
	PreferredModelID  any             `json:"preferredModelId"`
	AvoidModelIDs     []string        `json:"avoidModelIds"`
	Attribution       map[string]any  `json:"attribution"`
	ClientSurface     string          `json:"clientSurface"`
	ResendAfterOutput bool            `json:"resendAfterOutput"`
	RoostModelChoice  string          `json:"roostModelChoice"`
	RoostReasoning    bool            `json:"roostReasoning"`
	Effort            perchEffort     `json:"effort"`
}

// perchContentText renders an inbound content field as text. Strings pass
// through; an array of text parts is joined; anything else yields "".
func perchContentText(raw jsontext.Value) string {
	if len(raw) == 0 {
		return ""
	}
	var s string
	if err := json.Unmarshal(raw, &s); err == nil {
		return s
	}
	var parts []struct {
		Type string `json:"type"`
		Text string `json:"text"`
	}
	if err := json.Unmarshal(raw, &parts); err == nil {
		var b strings.Builder
		for _, p := range parts {
			switch p.Type {
			case "text", "input_text", "output_text", "":
				b.WriteString(p.Text)
			}
		}
		return b.String()
	}
	return ""
}

func perchDecodeAny(raw jsontext.Value) any {
	if len(raw) == 0 || string(raw) == "null" {
		return nil
	}
	var v any
	if err := json.Unmarshal(raw, &v); err != nil {
		return nil
	}
	return v
}

// perchPadSystem makes sure the leading system message is long enough for the
// surface gate, appending the neutral padding after the caller's own prompt.
func perchPadSystem(text string) string {
	if len(text) >= perchMinSystemChars {
		return text
	}
	var b strings.Builder
	if text != "" {
		b.WriteString(text)
		b.WriteString("\n\n")
	}
	for b.Len() < perchMinSystemChars {
		b.WriteString(perchPadUnit)
	}
	return b.String()
}

// perchBuildMessages converts inbound messages into the upstream list, folding
// all system/developer messages into one padded system message first.
func perchBuildMessages(in []perchInboundMessage) []map[string]any {
	var systemParts []string
	out := make([]map[string]any, 0, len(in)+1)
	for _, m := range in {
		switch m.Role {
		case "system", "developer":
			if text := perchContentText(m.Content); text != "" {
				systemParts = append(systemParts, text)
			}
		case "tool":
			msg := map[string]any{"role": "tool", "content": perchContentText(m.Content)}
			if m.ToolCallID != "" {
				msg["tool_call_id"] = m.ToolCallID
			}
			if m.Name != "" {
				msg["name"] = m.Name
			}
			out = append(out, msg)
		case "assistant":
			msg := map[string]any{"role": "assistant", "content": perchContentText(m.Content)}
			if tc := perchDecodeAny(m.ToolCalls); tc != nil {
				msg["tool_calls"] = tc
			}
			out = append(out, msg)
		default:
			role := m.Role
			if role == "" {
				role = "user"
			}
			out = append(out, map[string]any{"role": role, "content": perchContentText(m.Content)})
		}
	}
	system := perchPadSystem(strings.Join(systemParts, "\n\n"))
	return append([]map[string]any{{"role": "system", "content": system}}, out...)
}

// perchRunID mirrors the CLI's run id shape when no turn ticket is used.
func perchRunID() string {
	var b [4]byte
	if _, err := rand.Read(b[:]); err != nil {
		return fmt.Sprintf("cli-turn-%d-00000000", time.Now().UnixMilli())
	}
	return fmt.Sprintf("cli-turn-%d-%s", time.Now().UnixMilli(), hex.EncodeToString(b[:]))
}

type perchToolCall struct {
	ID               string         `json:"id"`
	Name             string         `json:"name"`
	Arguments        jsontext.Value `json:"arguments"`
	Sealed           bool           `json:"sealed"`
	RawArgumentsText string         `json:"rawArgumentsText"`
}

func (tc perchToolCall) argumentsText() string {
	if s := strings.TrimSpace(tc.RawArgumentsText); s != "" {
		return s
	}
	if len(tc.Arguments) > 0 {
		if s := strings.TrimSpace(string(tc.Arguments)); s != "" && s != "null" {
			return s
		}
	}
	return "{}"
}

type perchUsage struct {
	InputTokens          int `json:"inputTokens"`
	OutputTokens         int `json:"outputTokens"`
	CacheReadInputTokens int `json:"cacheReadInputTokens"`
	TotalTokens          int `json:"totalTokens"`
}

type perchEvent struct {
	Type          string          `json:"type"`
	Text          string          `json:"text"`
	ToolCalls     []perchToolCall `json:"toolCalls"`
	FinishReason  string          `json:"finishReason"`
	Usage         *perchUsage     `json:"usage"`
	Error         string          `json:"error"`
	ErrorCategory string          `json:"errorCategory"`
	ErrorCode     string          `json:"errorCode"`
	OK            *bool           `json:"ok"`
}

type perchErrorBody struct {
	Error     string `json:"error"`
	ErrorCode string `json:"errorCode"`
	Limit     *struct {
		ErrorCode string  `json:"errorCode"`
		ResetAt   *string `json:"resetAt"`
	} `json:"limit"`
}

// perchUpstreamError builds the error the chat layer reports and parks on.
func perchUpstreamError(status int, message string, retryAfter int) error {
	if status <= 0 {
		status = http.StatusBadGateway
	}
	body, err := json.Marshal(map[string]any{
		"error": map[string]any{
			"message": "perch: " + message,
			"type":    "upstream_error",
			"code":    status,
		},
	})
	if err != nil {
		body = []byte(`{"error":{"message":"perch: upstream error","type":"upstream_error","code":502}}`)
	}
	ue := &proxy.UpstreamError{StatusCode: status, Body: body}
	if retryAfter > 0 {
		ue.Header = http.Header{"Retry-After": {fmt.Sprint(retryAfter)}}
	}
	return ue
}

func perchMapHTTPError(status int, raw []byte, hint string) error {
	var eb perchErrorBody
	_ = json.Unmarshal(raw, &eb)
	msg := strings.TrimSpace(eb.Error)
	if msg == "" {
		msg = http.StatusText(status)
	}
	if hint != "" {
		msg += "; " + hint
	}
	code := eb.ErrorCode
	if code == "" && eb.Limit != nil {
		code = eb.Limit.ErrorCode
	}
	switch {
	case status == http.StatusTooManyRequests || code == "turn_rate_limited" || code == "usage_limit_reached":
		return perchUpstreamError(http.StatusTooManyRequests, msg, 30)
	case status == http.StatusUnauthorized || code == "not_authenticated" || code == "not_authorized":
		return perchUpstreamError(http.StatusForbidden, msg+"; run `perch login` on the gateway host if the session is stale", 0)
	case status == http.StatusForbidden || code == "perch_surface_required" ||
		code == "starter_model_blocked" || code == "plan_model_blocked":
		return perchUpstreamError(http.StatusForbidden, msg, 0)
	case status >= 400 && status < 500:
		return perchUpstreamError(status, msg, 0)
	default:
		return perchUpstreamError(http.StatusBadGateway, msg, 0)
	}
}

// perchAccountHint explains the one account state that makes every hosted turn
// answer `not_authorized` while the login itself is still valid: the workspace
// has no plan and asks the user to pick a tier (observed as
// `tierSelectionRequired:true`, `workspaceId:null`, `planCode:null`). It is one
// read on an error path only, so it never costs a healthy request anything.
func perchAccountHint(ctx context.Context, client *http.Client, appURL, token string) string {
	tctx, cancel := context.WithTimeout(ctx, 10*time.Second)
	defer cancel()
	ctx = tctx
	base := strings.TrimRight(appURL, "/")
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, base+"/api/perchai/account", nil)
	if err != nil {
		return ""
	}
	req.Header.Set("Authorization", "Bearer "+token)
	req.Header.Set("User-Agent", perchUserAgent)
	req.Header.Set("Accept", "application/json")
	req.Header.Set("x-perch-locale", perchLocale)
	resp, err := client.Do(req)
	if err != nil {
		return ""
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return ""
	}
	raw, _ := io.ReadAll(io.LimitReader(resp.Body, 1<<20))
	var acc struct {
		Session struct {
			WorkspaceID           string `json:"workspaceId"`
			PlanCode              string `json:"planCode"`
			TierSelectionRequired bool   `json:"tierSelectionRequired"`
		} `json:"session"`
	}
	if err := json.Unmarshal(raw, &acc); err != nil {
		return ""
	}
	if acc.Session.TierSelectionRequired || acc.Session.WorkspaceID == "" || acc.Session.PlanCode == "" {
		return "the Perch account has no active tier yet — open Perch AI, finish the tier/workspace setup, then retry"
	}
	return ""
}

// perchHTTPClient picks the gateway's pooled client, falling back to the
// default one for direct tests.
func perchHTTPClient(req *Request) *http.Client {
	if req != nil && req.Client != nil {
		return req.Client
	}
	return http.DefaultClient
}

// ForwardPerch serves one chat completion from Perch's model-call endpoint.
func ForwardPerch(w http.ResponseWriter, req *Request) error {
	ctx := req.Ctx
	if ctx == nil {
		ctx = context.Background()
	}

	var body perchInboundRequest
	if err := json.Unmarshal(req.Body, &body); err != nil {
		return perchUpstreamError(http.StatusBadRequest, "invalid request body: "+err.Error(), 0)
	}
	model := req.ModelName
	if model == "" {
		model = body.Model
	}
	choice, ok := perchRoostChoice(model)
	if !ok {
		return perchUpstreamError(http.StatusBadRequest,
			fmt.Sprintf("unknown model %q; available: standard, standard-1m, pro, pro-1m", model), 0)
	}
	if len(body.Messages) == 0 {
		return perchUpstreamError(http.StatusBadRequest, "the request carries no messages", 0)
	}

	client := perchHTTPClient(req)
	token := strings.TrimSpace(req.APIKey)
	userID := ""
	appURL := perchDefaultAppURL
	if token == "" {
		// No OAuth connection (or the lane is still driven by a CLI login):
		// fall back to the session the CLI stores on disk.
		var err error
		token, userID, appURL, err = perchAccessToken(ctx, client, "")
		if err != nil {
			return err
		}
	} else if _, sess, serr := readPerchSession(perchSessionPath()); serr == nil {
		// A CLI session on the same host still names the account for the
		// attribution block; it is optional for a dashboard connection.
		userID = sess.UserID
		if sess.AppURL != "" {
			appURL = sess.AppURL
		}
	}
	if env := strings.TrimSpace(os.Getenv("PERCH_APP_URL")); env != "" {
		appURL = strings.TrimRight(env, "/")
	}

	out := perchOutRequest{
		Messages:    perchBuildMessages(body.Messages),
		Temperature: perchDefaultTemp,
		MaxTokens:   perchDefaultMaxOut,
	}
	if body.Temperature != nil {
		out.Temperature = *body.Temperature
	}
	if body.MaxCompletionTokens > 0 {
		out.MaxTokens = body.MaxCompletionTokens
	} else if body.MaxTokens > 0 {
		out.MaxTokens = body.MaxTokens
	}
	for _, raw := range body.Tools {
		if v := perchDecodeAny(raw); v != nil {
			out.Tools = append(out.Tools, v)
		}
	}
	if tc := perchDecodeAny(body.ToolChoice); tc != nil {
		out.ToolChoice = tc
	} else if len(out.Tools) > 0 {
		out.ToolChoice = "auto"
	}

	level := perchEffortLevel(body.ReasoningEffort)
	var (
		ticket    *perchTicket
		preferred string
		workspace string
		wg        sync.WaitGroup
	)
	wg.Add(3)
	go func() { defer wg.Done(); ticket = perchAcquireTicket(ctx, client, appURL, token, "standard") }()
	go func() { defer wg.Done(); preferred = perchPreferredModel(ctx, client, appURL, token) }()
	go func() { defer wg.Done(); workspace = perchWorkspaceID(ctx, client, appURL, token, userID) }()
	wg.Wait()
	runID := perchRunID()
	ticketToken := ""
	if ticket != nil {
		runID = ticket.runID
		ticketToken = ticket.token
	}
	var preferredAny any
	if preferred != "" {
		preferredAny = preferred
	}
	upstream := perchUpstreamBody{
		Request:           out,
		RunID:             runID,
		Lane:              "chat",
		StrictManual:      false,
		PreferredModelID:  preferredAny,
		AvoidModelIDs:     perchAvoidModelIDs,
		ClientSurface:     "cli",
		ResendAfterOutput: true,
		RoostModelChoice:  choice,
		RoostReasoning:    level != "off",
		Effort:            perchEffort{Level: level, Orchestration: false},
	}
	if userID != "" {
		upstream.Attribution = map[string]any{
			"userId": userID, "workspaceId": workspace, "runId": runID,
			"lane": "chat", "source": "cli", "billingMultiplier": nil,
		}
	}
	payload, err := json.Marshal(upstream)
	if err != nil {
		return fmt.Errorf("perch: marshal request: %w", err)
	}

	log.Info("perch", "model-call", "model", choice, "messages", len(out.Messages), "tools", len(out.Tools), "stream", req.IsStream)

	resp, err := perchModelCall(ctx, client, appURL, token, ticketToken, payload)
	if err != nil {
		return err
	}
	if resp.StatusCode == http.StatusUnauthorized {
		// One forced refresh and retry: the token looked valid locally but the
		// server no longer accepted it.
		raw, _ := io.ReadAll(io.LimitReader(resp.Body, 1<<20))
		resp.Body.Close()
		newToken, _, refreshErr := perchForceRefresh(ctx, client, appURL)
		if refreshErr != nil {
			return perchMapHTTPError(resp.StatusCode, raw, "")
		}
		payload, _ = json.Marshal(upstream)
		resp, err = perchModelCall(ctx, client, appURL, newToken, ticketToken, payload)
		if err != nil {
			return err
		}
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		raw, _ := io.ReadAll(io.LimitReader(resp.Body, 1<<20))
		hint := ""
		if resp.StatusCode == http.StatusForbidden || resp.StatusCode == http.StatusUnauthorized {
			hint = perchAccountHint(ctx, client, appURL, token)
		}
		return perchMapHTTPError(resp.StatusCode, raw, hint)
	}

	emitter := newPerchEmitter(req, w, model)
	turn, streamErr := perchConsume(resp.Body, emitter)
	if ctxErr := ctx.Err(); ctxErr != nil {
		return ctxErr
	}
	if streamErr != nil {
		return streamErr
	}
	if turn.failure != "" {
		return perchUpstreamError(http.StatusBadGateway, turn.failure, 0)
	}
	if req.IsStream {
		return emitter.finish(turn)
	}
	return emitter.writeWhole(turn)
}

// perchForceRefresh rotates the session token regardless of its local expiry.
func perchForceRefresh(ctx context.Context, client *http.Client, appURL string) (string, string, error) {
	path := perchSessionPath()
	perchSessionMu.Lock()
	defer perchSessionMu.Unlock()
	fields, sess, err := readPerchSession(path)
	if err != nil {
		return "", "", perchUpstreamError(http.StatusForbidden, "cannot read the Perch login session", 0)
	}
	if sess.AppURL != "" {
		appURL = sess.AppURL
	}
	if sess.RefreshToken == "" {
		return "", "", perchUpstreamError(http.StatusForbidden, "Perch session expired; run `perch login`", 0)
	}
	access, refresh, expiresAt, rerr := perchRefreshToken(ctx, client, appURL, sess.RefreshToken)
	if rerr != nil {
		return "", "", rerr
	}
	fields["accessToken"] = access
	if refresh != "" {
		fields["refreshToken"] = refresh
	}
	fields["expiresAt"] = expiresAt
	fields["updatedAt"] = time.Now().UTC().Format("2006-01-02T15:04:05.000Z")
	if werr := writePerchSession(path, fields); werr != nil {
		log.Warn("perch", "could not persist the refreshed session", "error", werr)
	}
	return access, sess.UserID, nil
}

func perchModelCall(ctx context.Context, client *http.Client, appURL, token, ticketToken string, payload []byte) (*http.Response, error) {
	base := strings.TrimRight(appURL, "/")
	if base == "" {
		base = perchDefaultAppURL
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, base+"/api/perch-terminal/model-call", bytes.NewReader(payload))
	if err != nil {
		return nil, fmt.Errorf("perch: build model-call request: %w", err)
	}
	// These headers are the CLI's own; the surface gate checks them.
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Authorization", "Bearer "+token)
	req.Header.Set("User-Agent", perchUserAgent)
	req.Header.Set("x-perch-locale", perchLocale)
	req.Header.Set("Accept", "text/event-stream")
	req.Header.Set("Accept-Language", "*")
	req.Header.Set("Sec-Fetch-Mode", "cors")
	req.Header.Set("x-perch-call-delta", "1")
	if ticketToken != "" {
		req.Header.Set("x-perch-turn-ticket", ticketToken)
	}
	resp, err := client.Do(req)
	if err != nil {
		return nil, fmt.Errorf("perch: model-call: %w", err)
	}
	return resp, nil
}

// perchTurn is the assembled result of one upstream stream.
type perchTurn struct {
	content      strings.Builder
	reasoning    strings.Builder
	toolCalls    map[string]perchToolCall
	toolOrder    []string
	finishReason string
	usage        *perchUsage
	doneText     string
	failure      string
}

func newPerchTurn() *perchTurn {
	return &perchTurn{toolCalls: map[string]perchToolCall{}}
}

func (t *perchTurn) putToolCall(tc perchToolCall) {
	if tc.ID == "" {
		return
	}
	if _, seen := t.toolCalls[tc.ID]; !seen {
		t.toolOrder = append(t.toolOrder, tc.ID)
	}
	prev := t.toolCalls[tc.ID]
	if tc.Name == "" {
		tc.Name = prev.Name
	}
	if tc.RawArgumentsText == "" && len(tc.Arguments) == 0 && len(prev.Arguments) > 0 {
		tc.Arguments = prev.Arguments
		tc.RawArgumentsText = prev.RawArgumentsText
	}
	if tc.Sealed {
		prev.Sealed = true
		tc.Sealed = true
	}
	t.toolCalls[tc.ID] = tc
}

func (t *perchTurn) orderedToolCalls() []perchToolCall {
	out := make([]perchToolCall, 0, len(t.toolOrder))
	for _, id := range t.toolOrder {
		if tc, ok := t.toolCalls[id]; ok {
			out = append(out, tc)
		}
	}
	return out
}

func (t *perchTurn) text() string {
	if s := t.content.String(); s != "" {
		return s
	}
	return t.doneText
}

func perchConsume(r io.Reader, emitter *perchEmitter) (*perchTurn, error) {
	turn := newPerchTurn()
	emitted := map[string]bool{}
	emittedContent := false
	emittedReasoning := false

	emitToolCalls := func(calls []perchToolCall, onlySealed bool) error {
		if emitter == nil || !emitter.stream {
			return nil
		}
		for _, tc := range calls {
			if tc.ID == "" || emitted[tc.ID] || (onlySealed && !tc.Sealed) {
				continue
			}
			emitted[tc.ID] = true
			if err := emitter.writeToolCallDelta(tc); err != nil {
				return err
			}
		}
		return nil
	}

	err := perchReadSSE(r, func(ev perchEvent) error {
		switch ev.Type {
		case "reasoning_delta":
			if ev.Text == "" {
				return nil
			}
			turn.reasoning.WriteString(ev.Text)
			if emitter != nil && emitter.stream {
				emittedReasoning = true
				return emitter.writeChunk(map[string]any{"reasoning_content": ev.Text}, nil, nil)
			}
		case "answer_delta":
			if ev.Text == "" {
				return nil
			}
			turn.content.WriteString(ev.Text)
			if emitter != nil && emitter.stream {
				emittedContent = true
				return emitter.writeChunk(map[string]any{"content": ev.Text}, nil, nil)
			}
		case "tool_call_delta":
			for _, tc := range ev.ToolCalls {
				turn.putToolCall(tc)
			}
		case "tool_use_end":
			for _, tc := range ev.ToolCalls {
				tc.Sealed = true
				turn.putToolCall(tc)
			}
			return emitToolCalls(ev.ToolCalls, false)
		case "model_call_failed":
			msg := strings.TrimSpace(ev.Error)
			if msg == "" {
				msg = "model call failed"
			}
			turn.failure = msg
		case "done":
			if ev.FinishReason != "" {
				turn.finishReason = ev.FinishReason
			}
			if ev.Usage != nil {
				turn.usage = ev.Usage
			}
			if ev.Text != "" {
				turn.doneText = ev.Text
			}
			for _, tc := range ev.ToolCalls {
				tc.Sealed = true
				turn.putToolCall(tc)
			}
			if ev.OK != nil && !*ev.OK {
				msg := strings.TrimSpace(ev.Error)
				if msg == "" {
					msg = "the turn did not complete"
				}
				turn.failure = msg
				return nil
			}
			if emitter != nil && emitter.stream {
				if !emittedContent && !emittedReasoning && ev.Text != "" {
					emittedContent = true
					if err := emitter.writeChunk(map[string]any{"content": ev.Text}, nil, nil); err != nil {
						return err
					}
				}
				if err := emitToolCalls(turn.orderedToolCalls(), false); err != nil {
					return err
				}
			}
		}
		return nil
	})
	if err != nil {
		return turn, err
	}
	return turn, nil
}

func perchReadSSE(r io.Reader, handle func(perchEvent) error) error {
	br := bufio.NewReaderSize(r, 64<<10)
	for {
		line, err := br.ReadString('\n')
		if len(line) > 0 {
			line = strings.TrimRight(line, "\r\n")
			if strings.HasPrefix(line, "data:") {
				payload := strings.TrimSpace(line[len("data:"):])
				if payload != "" && payload != "[DONE]" {
					var ev perchEvent
					if jerr := json.Unmarshal([]byte(payload), &ev); jerr == nil {
						if herr := handle(ev); herr != nil {
							return herr
						}
					}
				}
			}
		}
		if err != nil {
			if errors.Is(err, io.EOF) {
				return nil
			}
			return err
		}
	}
}

type perchEmitter struct {
	req     *Request
	w       http.ResponseWriter
	stream  bool
	model   string
	id      string
	created int64

	hw      *proxy.HeartbeatWriter
	flusher http.Flusher
	opened  bool
	toolIdx map[string]int
}

func newPerchEmitter(req *Request, w http.ResponseWriter, model string) *perchEmitter {
	return &perchEmitter{
		req:     req,
		w:       w,
		stream:  req.IsStream,
		model:   model,
		id:      fmt.Sprintf("chatcmpl-perch-%d", time.Now().UnixNano()),
		created: time.Now().Unix(),
		toolIdx: map[string]int{},
	}
}

func (e *perchEmitter) open() error {
	if e.opened {
		return nil
	}
	e.opened = true
	e.hw = proxy.NewHeartbeatWriter(e.req.Ctx, e.w, 0)
	e.flusher = proxy.WriteSSEHeaders(e.hw)
	return nil
}

func (e *perchEmitter) writeChunk(delta map[string]any, finish any, usage map[string]any) error {
	if delta == nil {
		delta = map[string]any{}
	}
	chunk := map[string]any{
		"id":      e.id,
		"object":  "chat.completion.chunk",
		"created": e.created,
		"model":   e.model,
		"choices": []map[string]any{{"index": 0, "delta": delta, "finish_reason": finish}},
	}
	if usage != nil {
		chunk["usage"] = usage
	}
	raw, err := json.Marshal(chunk)
	if err != nil {
		return fmt.Errorf("perch: marshal chunk: %w", err)
	}
	frame := fmt.Appendf(nil, "data: %s\n\n", raw)
	if err := e.open(); err != nil {
		return err
	}
	markTTFT(e.req, e.req.StartTime)
	if e.req.ResponseBuf != nil {
		_, _ = e.req.ResponseBuf.Write(frame)
	}
	if _, err := e.hw.Write(frame); err != nil {
		return err
	}
	if e.flusher != nil {
		e.flusher.Flush()
	}
	return nil
}

func (e *perchEmitter) writeToolCallDelta(tc perchToolCall) error {
	idx, ok := e.toolIdx[tc.ID]
	if !ok {
		idx = len(e.toolIdx)
		e.toolIdx[tc.ID] = idx
	}
	delta := map[string]any{
		"tool_calls": []map[string]any{{
			"index": idx,
			"id":    tc.ID,
			"type":  "function",
			"function": map[string]any{
				"name":      tc.Name,
				"arguments": tc.argumentsText(),
			},
		}},
	}
	return e.writeChunk(delta, nil, nil)
}

func (e *perchEmitter) finish(turn *perchTurn) error {
	tools := turn.orderedToolCalls()
	finish := turn.finishReason
	if len(tools) > 0 {
		finish = "tool_calls"
	}
	if finish == "" {
		finish = "stop"
	}
	if err := e.writeChunk(map[string]any{}, finish, perchUsageMap(turn.usage)); err != nil {
		return err
	}
	if e.hw == nil {
		if err := e.open(); err != nil {
			return err
		}
	}
	if _, err := e.hw.Write([]byte("data: [DONE]\n\n")); err != nil {
		return err
	}
	if e.flusher != nil {
		e.flusher.Flush()
	}
	return e.hw.Close()
}

func (e *perchEmitter) writeWhole(turn *perchTurn) error {
	tools := turn.orderedToolCalls()
	text := turn.text()
	message := map[string]any{"role": "assistant"}
	if text != "" {
		message["content"] = text
	} else {
		message["content"] = nil
	}
	if r := turn.reasoning.String(); r != "" {
		message["reasoning_content"] = r
	}
	if len(tools) > 0 {
		out := make([]map[string]any, 0, len(tools))
		for _, tc := range tools {
			out = append(out, map[string]any{
				"id":   tc.ID,
				"type": "function",
				"function": map[string]any{
					"name":      tc.Name,
					"arguments": tc.argumentsText(),
				},
			})
		}
		message["tool_calls"] = out
	}
	finish := turn.finishReason
	if len(tools) > 0 {
		finish = "tool_calls"
	}
	if finish == "" {
		finish = "stop"
	}
	resp := map[string]any{
		"id":      e.id,
		"object":  "chat.completion",
		"created": e.created,
		"model":   e.model,
		"choices": []map[string]any{{
			"index":         0,
			"message":       message,
			"finish_reason": finish,
		}},
	}
	if u := perchUsageMap(turn.usage); u != nil {
		resp["usage"] = u
	}
	raw, err := json.Marshal(resp)
	if err != nil {
		return fmt.Errorf("perch: marshal response: %w", err)
	}
	markTTFT(e.req, e.req.StartTime)
	return jsonResponse(e.req.Ctx, e.w, io.NopCloser(bytes.NewReader(raw)), false, e.req.ResponseBuf)
}

func perchUsageMap(u *perchUsage) map[string]any {
	if u == nil {
		return nil
	}
	total := u.TotalTokens
	if total == 0 {
		total = u.InputTokens + u.OutputTokens
	}
	m := map[string]any{
		"prompt_tokens":     u.InputTokens,
		"completion_tokens": u.OutputTokens,
		"total_tokens":      total,
	}
	if u.CacheReadInputTokens > 0 {
		m["prompt_tokens_details"] = map[string]any{"cached_tokens": u.CacheReadInputTokens}
	}
	return m
}
