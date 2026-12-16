package executor

import (
	"context"
	json "encoding/json/v2"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"panrouter/proxy/internal/proxy"
)

func perchTestSession(t *testing.T, appURL string, expiresAt int64) string {
	t.Helper()
	perchTicketMu.Lock()
	perchTickets = map[string]*perchTicket{}
	perchTicketMu.Unlock()
	perchPreferredMu.Lock()
	perchPreferred = map[string]perchPreferredEntry{}
	perchPreferredMu.Unlock()
	perchWorkspaceMu.Lock()
	perchWorkspaces = map[string]perchWorkspaceEntry{}
	perchWorkspaceMu.Unlock()
	path := filepath.Join(t.TempDir(), "cli-auth-session.json")
	sess := map[string]any{
		"accessToken":  "tok-1",
		"refreshToken": "rt-1",
		"expiresAt":    expiresAt,
		"userId":       "user-1",
		"appUrl":       appURL,
		"email":        "tester@example.com",
	}
	raw, err := json.Marshal(sess)
	if err != nil {
		t.Fatalf("marshal session: %v", err)
	}
	if err := os.WriteFile(path, raw, 0o600); err != nil {
		t.Fatalf("write session: %v", err)
	}
	t.Setenv("PERCH_SESSION_FILE", path)
	return path
}

func perchTestRequest(t *testing.T, client *http.Client, model, body string, stream bool) (*Request, *httptest.ResponseRecorder) {
	t.Helper()
	return &Request{
		Ctx:       context.Background(),
		Client:    client,
		ModelName: model,
		Body:      []byte(body),
		IsStream:  stream,
		StartTime: time.Now(),
	}, httptest.NewRecorder()
}

const perchToolSSE = `: keepalive

data: {"type":"reasoning_delta","text":"Thinking"}
data: {"type":"answer_delta","text":"Checking. "}
data: {"type":"tool_call_delta","toolCalls":[{"id":"call_1","name":"get_weather","arguments":{},"sealed":false}]}
data: {"type":"tool_use_end","toolCalls":[{"id":"call_1","name":"get_weather","arguments":{"city":"Jakarta"},"sealed":true,"rawArgumentsText":"{\"city\":\"Jakarta\"}"}]}
data: {"type":"done","ok":true,"text":"Checking. ","finishReason":"tool_calls","toolCalls":[{"id":"call_1","name":"get_weather","arguments":{"city":"Jakarta"},"sealed":true,"rawArgumentsText":"{\"city\":\"Jakarta\"}"}],"usage":{"inputTokens":10,"outputTokens":5,"cacheReadInputTokens":2,"totalTokens":15}}

`

func TestForwardPerchToolCallNonStream(t *testing.T) {
	var gotBody map[string]any
	var gotHeaders http.Header
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/api/perch-terminal/model-call" {
			http.NotFound(w, r)
			return
		}
		gotHeaders = r.Header.Clone()
		raw, _ := io.ReadAll(r.Body)
		if err := json.Unmarshal(raw, &gotBody); err != nil {
			t.Errorf("decode upstream body: %v", err)
		}
		w.Header().Set("Content-Type", "text/event-stream")
		_, _ = io.WriteString(w, perchToolSSE)
	}))
	defer srv.Close()
	perchTestSession(t, srv.URL, time.Now().Unix()+3600)

	body := `{"model":"perch/standard","messages":[{"role":"user","content":"Call get_weather for Jakarta."}],` +
		`"tools":[{"type":"function","function":{"name":"get_weather","description":"weather","parameters":{"type":"object","properties":{"city":{"type":"string"}},"required":["city"]}}}]}`
	req, rec := perchTestRequest(t, srv.Client(), "standard", body, false)
	if err := ForwardPerch(rec, req); err != nil {
		t.Fatalf("ForwardPerch: %v", err)
	}
	if got := gotHeaders.Get("Authorization"); got != "Bearer tok-1" {
		t.Errorf("Authorization = %q", got)
	}
	if got := gotHeaders.Get("x-perch-call-delta"); got != "1" {
		t.Errorf("x-perch-call-delta = %q", got)
	}
	if got := gotHeaders.Get("User-Agent"); got != perchUserAgent {
		t.Errorf("User-Agent = %q", got)
	}
	if got := gotHeaders.Get("Origin"); got != "" {
		t.Errorf("Origin must be absent, got %q", got)
	}
	if got, _ := gotBody["roostModelChoice"].(string); got != "standard" {
		t.Errorf("roostModelChoice = %q", got)
	}
	outReq, _ := gotBody["request"].(map[string]any)
	msgs, _ := outReq["messages"].([]any)
	if len(msgs) != 2 {
		t.Fatalf("upstream messages = %d, want 2", len(msgs))
	}
	sys, _ := msgs[0].(map[string]any)
	sysText, _ := sys["content"].(string)
	if len(sysText) < perchMinSystemChars {
		t.Errorf("system prompt length = %d, want >= %d", len(sysText), perchMinSystemChars)
	}
	tools, _ := outReq["tools"].([]any)
	if len(tools) != 1 {
		t.Errorf("upstream tools = %d, want 1", len(tools))
	}
	if got, _ := outReq["toolChoice"].(string); got != "auto" {
		t.Errorf("toolChoice = %q, want auto", got)
	}

	var resp struct {
		Choices []struct {
			Message struct {
				Content          *string `json:"content"`
				ReasoningContent string  `json:"reasoning_content"`
				ToolCalls        []struct {
					ID       string `json:"id"`
					Type     string `json:"type"`
					Function struct {
						Name      string `json:"name"`
						Arguments string `json:"arguments"`
					} `json:"function"`
				} `json:"tool_calls"`
			} `json:"message"`
			FinishReason string `json:"finish_reason"`
		} `json:"choices"`
		Usage struct {
			PromptTokens     int `json:"prompt_tokens"`
			CompletionTokens int `json:"completion_tokens"`
			TotalTokens      int `json:"total_tokens"`
		} `json:"usage"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &resp); err != nil {
		t.Fatalf("decode response: %v (body=%s)", err, rec.Body.String())
	}
	if len(resp.Choices) != 1 || resp.Choices[0].FinishReason != "tool_calls" {
		t.Fatalf("choices = %+v", resp.Choices)
	}
	msg := resp.Choices[0].Message
	if msg.Content == nil || *msg.Content != "Checking. " {
		t.Errorf("content = %v", msg.Content)
	}
	if msg.ReasoningContent != "Thinking" {
		t.Errorf("reasoning_content = %q", msg.ReasoningContent)
	}
	if len(msg.ToolCalls) != 1 {
		t.Fatalf("tool_calls = %+v", msg.ToolCalls)
	}
	tc := msg.ToolCalls[0]
	if tc.ID != "call_1" || tc.Type != "function" || tc.Function.Name != "get_weather" || tc.Function.Arguments != `{"city":"Jakarta"}` {
		t.Errorf("tool call = %+v", tc)
	}
	if resp.Usage.TotalTokens != 15 || resp.Usage.PromptTokens != 10 || resp.Usage.CompletionTokens != 5 {
		t.Errorf("usage = %+v", resp.Usage)
	}
}

func TestForwardPerchStreamsToolCallDeltas(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/event-stream")
		_, _ = io.WriteString(w, perchToolSSE)
	}))
	defer srv.Close()
	perchTestSession(t, srv.URL, time.Now().Unix()+3600)

	body := `{"model":"perch/standard","stream":true,"messages":[{"role":"user","content":"Call get_weather for Jakarta."}],` +
		`"tools":[{"type":"function","function":{"name":"get_weather","parameters":{"type":"object"}}}]}`
	req, rec := perchTestRequest(t, srv.Client(), "standard", body, true)
	if err := ForwardPerch(rec, req); err != nil {
		t.Fatalf("ForwardPerch: %v", err)
	}
	if ct := rec.Header().Get("Content-Type"); !strings.HasPrefix(ct, "text/event-stream") {
		t.Errorf("Content-Type = %q", ct)
	}
	stream := rec.Body.String()
	if !strings.Contains(stream, `"tool_calls"`) {
		t.Errorf("stream missing tool_calls delta: %s", stream)
	}
	if !strings.Contains(stream, `"name":"get_weather"`) || !strings.Contains(stream, `"arguments":"{\"city\":\"Jakarta\"}"`) {
		t.Errorf("stream missing tool call payload: %s", stream)
	}
	if !strings.Contains(stream, `"finish_reason":"tool_calls"`) {
		t.Errorf("stream missing tool_calls finish: %s", stream)
	}
	if !strings.Contains(stream, `"total_tokens":15`) {
		t.Errorf("stream missing usage: %s", stream)
	}
	if !strings.HasSuffix(stream, "data: [DONE]\n\n") {
		t.Errorf("stream missing [DONE]: %q", stream[len(stream)-40:])
	}
}

func TestForwardPerchPassesToolResultTurn(t *testing.T) {
	var gotMessages []any
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		raw, _ := io.ReadAll(r.Body)
		var body map[string]any
		_ = json.Unmarshal(raw, &body)
		outReq, _ := body["request"].(map[string]any)
		gotMessages, _ = outReq["messages"].([]any)
		w.Header().Set("Content-Type", "text/event-stream")
		_, _ = io.WriteString(w, "data: {\"type\":\"answer_delta\",\"text\":\"Jakarta 31C.\"}\n"+
			"data: {\"type\":\"done\",\"ok\":true,\"text\":\"Jakarta 31C.\",\"finishReason\":\"stop\"}\n\n")
	}))
	defer srv.Close()
	perchTestSession(t, srv.URL, time.Now().Unix()+3600)

	body := `{"model":"perch/standard","messages":[` +
		`{"role":"system","content":"Be brief."},` +
		`{"role":"user","content":"Weather?"},` +
		`{"role":"assistant","content":"","tool_calls":[{"id":"call_1","type":"function","function":{"name":"get_weather","arguments":"{\"city\":\"Jakarta\"}"}}]},` +
		`{"role":"tool","tool_call_id":"call_1","content":"{\"temp_c\":31}"}]}`
	req, rec := perchTestRequest(t, srv.Client(), "standard", body, false)
	if err := ForwardPerch(rec, req); err != nil {
		t.Fatalf("ForwardPerch: %v", err)
	}
	if len(gotMessages) != 4 {
		t.Fatalf("upstream messages = %d, want 4", len(gotMessages))
	}
	sys, _ := gotMessages[0].(map[string]any)
	if s, _ := sys["content"].(string); !strings.HasPrefix(s, "Be brief.") || len(s) < perchMinSystemChars {
		t.Errorf("system message = %q...", s[:min(len(s), 60)])
	}
	assistant, _ := gotMessages[2].(map[string]any)
	if assistant["tool_calls"] == nil {
		t.Errorf("assistant tool_calls dropped: %+v", assistant)
	}
	toolMsg, _ := gotMessages[3].(map[string]any)
	if toolMsg["role"] != "tool" || toolMsg["tool_call_id"] != "call_1" || toolMsg["content"] != `{"temp_c":31}` {
		t.Errorf("tool message = %+v", toolMsg)
	}
	if !strings.Contains(rec.Body.String(), "Jakarta 31C.") {
		t.Errorf("body = %s", rec.Body.String())
	}
}

func TestForwardPerchMapsRateLimitTo429(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusTooManyRequests)
		_, _ = io.WriteString(w, `{"ok":false,"error":"turn rate limit reached","errorCode":"turn_rate_limited"}`)
	}))
	defer srv.Close()
	perchTestSession(t, srv.URL, time.Now().Unix()+3600)

	req, rec := perchTestRequest(t, srv.Client(), "standard",
		`{"model":"perch/standard","messages":[{"role":"user","content":"hi"}]}`, false)
	err := ForwardPerch(rec, req)
	var ue *proxy.UpstreamError
	if !errors.As(err, &ue) {
		t.Fatalf("err = %T %v, want *proxy.UpstreamError", err, err)
	}
	if ue.StatusCode != http.StatusTooManyRequests {
		t.Errorf("status = %d, want 429", ue.StatusCode)
	}
	if got := ue.Header.Get("Retry-After"); got != "30" {
		t.Errorf("Retry-After = %q, want 30", got)
	}
	if !strings.Contains(string(ue.Body), "turn rate limit reached") {
		t.Errorf("body = %s", ue.Body)
	}
}

func TestForwardPerchRefreshesExpiredSession(t *testing.T) {
	var gotAuth string
	var refreshed bool
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch {
		case r.URL.Path == "/api/perch-terminal/cli-auth/config":
			_, _ = io.WriteString(w, `{"ok":true,"supabaseAnonKey":"anon-key"}`)
		case r.URL.Path == "/data-edge/auth/v1/token":
			refreshed = true
			if got := r.Header.Get("apikey"); got != "anon-key" {
				t.Errorf("apikey = %q", got)
			}
			if got := r.Header.Get("Authorization"); got != "Bearer anon-key" {
				t.Errorf("refresh Authorization = %q", got)
			}
			raw, _ := io.ReadAll(r.Body)
			if !strings.Contains(string(raw), `"refresh_token":"rt-1"`) {
				t.Errorf("refresh body = %s", raw)
			}
			_, _ = io.WriteString(w, `{"access_token":"tok-2","refresh_token":"rt-2","expires_in":3600,"expires_at":9999999999}`)
		case r.URL.Path == "/api/perch-terminal/model-call":
			gotAuth = r.Header.Get("Authorization")
			w.Header().Set("Content-Type", "text/event-stream")
			_, _ = io.WriteString(w, "data: {\"type\":\"answer_delta\",\"text\":\"ok\"}\n"+
				"data: {\"type\":\"done\",\"ok\":true,\"text\":\"ok\",\"finishReason\":\"stop\"}\n\n")
		default:
			http.NotFound(w, r)
		}
	}))
	defer srv.Close()
	path := perchTestSession(t, srv.URL, time.Now().Unix()-100)

	req, rec := perchTestRequest(t, srv.Client(), "standard",
		`{"model":"perch/standard","messages":[{"role":"user","content":"hi"}]}`, false)
	if err := ForwardPerch(rec, req); err != nil {
		t.Fatalf("ForwardPerch: %v", err)
	}
	if !refreshed {
		t.Fatal("expected the expired session to be refreshed")
	}
	if gotAuth != "Bearer tok-2" {
		t.Errorf("model-call Authorization = %q, want Bearer tok-2", gotAuth)
	}
	raw, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("read session: %v", err)
	}
	var saved map[string]any
	if err := json.Unmarshal(raw, &saved); err != nil {
		t.Fatalf("decode session: %v", err)
	}
	if saved["accessToken"] != "tok-2" || saved["refreshToken"] != "rt-2" {
		t.Errorf("saved session = %v", saved)
	}
}

func TestForwardPerchExplainsAMissingTier(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/api/perch-terminal/model-call":
			w.Header().Set("Content-Type", "application/json")
			w.WriteHeader(http.StatusForbidden)
			_, _ = io.WriteString(w, `{"ok":false,"error":"Not authorized","errorCode":"not_authorized"}`)
		case "/api/perchai/account":
			_, _ = io.WriteString(w, `{"ok":true,"session":{"userId":"user-1","workspaceId":null,"planCode":null,"tierSelectionRequired":true}}`)
		default:
			http.NotFound(w, r)
		}
	}))
	defer srv.Close()
	perchTestSession(t, srv.URL, time.Now().Unix()+3600)

	req, rec := perchTestRequest(t, srv.Client(), "standard",
		`{"model":"perch/standard","messages":[{"role":"user","content":"hi"}]}`, false)
	err := ForwardPerch(rec, req)
	var ue *proxy.UpstreamError
	if !errors.As(err, &ue) {
		t.Fatalf("err = %T %v, want *proxy.UpstreamError", err, err)
	}
	if ue.StatusCode != http.StatusForbidden {
		t.Errorf("status = %d, want 403", ue.StatusCode)
	}
	if !strings.Contains(string(ue.Body), "no active tier") {
		t.Errorf("body lacks the tier hint: %s", ue.Body)
	}
}

func TestForwardPerchUsesTicketAndPreferredModel(t *testing.T) {
	var ticketReqs, modelCalls int
	var gotTicket, gotRunID, gotPreferred string
	var gotWorkspace string
	var gotAvoid int
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/api/perch-terminal/turn-ticket":
			ticketReqs++
			_, _ = io.WriteString(w, `{"ok":true,"ticket":"tk-1","ticketId":"tid-1","runId":"tkt-run-1","profile":"standard","expiresAt":"`+
				time.Now().Add(5*time.Minute).UTC().Format(time.RFC3339)+`"}`)
		case "/api/perch-terminal/public-model-default":
			_, _ = io.WriteString(w, `{"ok":true,"selection":{"chatModelId":"wandb-qwen3-6-35b-a3b"}}`)
		case "/api/perchai/account":
			_, _ = io.WriteString(w, `{"ok":true,"session":{"userId":"user-1","workspaceId":"ws-1","planCode":"starter"}}`)
		case "/api/perch-terminal/model-call":
			modelCalls++
			gotTicket = r.Header.Get("x-perch-turn-ticket")
			raw, _ := io.ReadAll(r.Body)
			var body map[string]any
			_ = json.Unmarshal(raw, &body)
			gotRunID, _ = body["runId"].(string)
			gotPreferred, _ = body["preferredModelId"].(string)
			avoid, _ := body["avoidModelIds"].([]any)
			gotAvoid = len(avoid)
			attr, _ := body["attribution"].(map[string]any)
			gotWorkspace, _ = attr["workspaceId"].(string)
			w.Header().Set("Content-Type", "text/event-stream")
			_, _ = io.WriteString(w, "data: {\"type\":\"done\",\"ok\":true,\"text\":\"ok\",\"finishReason\":\"stop\"}\n\n")
		default:
			http.NotFound(w, r)
		}
	}))
	defer srv.Close()
	perchTestSession(t, srv.URL, time.Now().Unix()+3600)

	for i := 0; i < 2; i++ {
		req, rec := perchTestRequest(t, srv.Client(), "standard",
			`{"model":"perch/standard","messages":[{"role":"user","content":"hi"}]}`, false)
		if err := ForwardPerch(rec, req); err != nil {
			t.Fatalf("call %d: ForwardPerch: %v", i, err)
		}
	}
	if ticketReqs != 1 {
		t.Errorf("turn-ticket requests = %d, want 1 (ticket reused)", ticketReqs)
	}
	if modelCalls != 2 {
		t.Errorf("model calls = %d, want 2", modelCalls)
	}
	if gotTicket != "tk-1" {
		t.Errorf("x-perch-turn-ticket = %q", gotTicket)
	}
	if gotRunID != "tkt-run-1" {
		t.Errorf("runId = %q, want the ticket's", gotRunID)
	}
	if gotPreferred != "wandb-qwen3-6-35b-a3b" {
		t.Errorf("preferredModelId = %q", gotPreferred)
	}
	if gotAvoid != len(perchAvoidModelIDs) {
		t.Errorf("avoidModelIds = %d, want %d", gotAvoid, len(perchAvoidModelIDs))
	}
	if gotWorkspace != "ws-1" {
		t.Errorf("attribution.workspaceId = %q", gotWorkspace)
	}
}

func TestForwardPerchUsesConnectionTokenWithoutSession(t *testing.T) {
	var gotAuth string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/api/perch-terminal/model-call" {
			http.NotFound(w, r)
			return
		}
		gotAuth = r.Header.Get("Authorization")
		w.Header().Set("Content-Type", "text/event-stream")
		_, _ = io.WriteString(w, "data: {\"type\":\"done\",\"ok\":true,\"text\":\"ok\",\"finishReason\":\"stop\"}\n\n")
	}))
	defer srv.Close()
	t.Setenv("PERCH_SESSION_FILE", filepath.Join(t.TempDir(), "missing.json"))
	t.Setenv("PERCH_APP_URL", srv.URL)
	perchTicketMu.Lock()
	perchTickets = map[string]*perchTicket{}
	perchTicketMu.Unlock()

	req, rec := perchTestRequest(t, srv.Client(), "standard",
		`{"model":"perch/standard","messages":[{"role":"user","content":"hi"}]}`, false)
	req.APIKey = "conn-token"
	if err := ForwardPerch(rec, req); err != nil {
		t.Fatalf("ForwardPerch: %v", err)
	}
	if gotAuth != "Bearer conn-token" {
		t.Errorf("Authorization = %q, want the connection token", gotAuth)
	}
}

func TestPerchPadSystem(t *testing.T) {
	if got := perchPadSystem(""); len(got) < perchMinSystemChars {
		t.Errorf("empty system padded to %d, want >= %d", len(got), perchMinSystemChars)
	}
	got := perchPadSystem("Keep this instruction.")
	if !strings.HasPrefix(got, "Keep this instruction.") {
		t.Errorf("original system prompt lost: %q", got[:40])
	}
	if len(got) < perchMinSystemChars {
		t.Errorf("padded length = %d, want >= %d", len(got), perchMinSystemChars)
	}
	long := strings.Repeat("x", perchMinSystemChars+10)
	if got := perchPadSystem(long); got != long {
		t.Errorf("long system prompt must pass through unchanged")
	}
}

func TestPerchRoostChoice(t *testing.T) {
	tests := []struct {
		model string
		want  string
		ok    bool
	}{
		{"standard", "standard", true},
		{"standard-1m", "standard 1m", true},
		{"standard 1m", "standard 1m", true},
		{"pro", "pro", true},
		{"pro-1m", "pro 1m", true},
		{"pro 1m", "pro 1m", true},
		{"unknown", "", false},
	}
	for _, tc := range tests {
		got, ok := perchRoostChoice(tc.model)
		if got != tc.want || ok != tc.ok {
			t.Errorf("perchRoostChoice(%q) = (%q, %v), want (%q, %v)", tc.model, got, ok, tc.want, tc.ok)
		}
	}
}
