package executor

import (
	"bytes"
	"context"
	"encoding/base64"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"regexp"
	"strings"
	"time"
	"unicode/utf16"

	json "encoding/json/v2"

	"panrouter/proxy/internal/proxy"
)

const (
	chatGptWebBaseURL   = "https://chatgpt.com"
	chatGptWebUserAgent = "Mozilla/5.0 (Macintosh; Intel Mac OS X 10_15_7) AppleWebKit/537.36 (KHTML, like Gecko) Chrome/149.0.0.0 Safari/537.36"

	chatGptWebPrepareHeader      = "OpenAI-Sentinel-Chat-Requirements-Prepare-Token"
	chatGptWebRequirementsHeader = "OpenAI-Sentinel-Chat-Requirements-Token"
	chatGptWebProofHeader        = "OpenAI-Sentinel-Proof-Token"
)

var (
	chatGptWebPollInterval = 1500 * time.Millisecond
	chatGptWebPollTimeout  = 180 * time.Second
	chatGptWebSSEDeadline  = 120 * time.Second
	chatGptWebImagePoll    = 5 * time.Second
	chatGptWebImageTimeout = 240 * time.Second
	chatGptWebConversation = regexp.MustCompile(`"conversation_id"\s*:\s*"([0-9a-f-]{36})"`)
)

func ChatGptWebUserAgent() string { return chatGptWebUserAgent }

type chatGptWebCookieEntry struct {
	Name  string `json:"name"`
	Value string `json:"value"`
}

func joinChatGptWebCookieEntries(entries []chatGptWebCookieEntry) string {
	parts := make([]string, 0, len(entries))
	for _, c := range entries {
		if c.Name != "" {
			parts = append(parts, c.Name+"="+c.Value)
		}
	}
	return strings.Join(parts, "; ")
}

// ChatGptWebCookieHeader normalizes the pasted ChatGPT credential into a Cookie
// header. It accepts a full cookie header, a bare session token, a Cookie-Editor
// JSON array export, or a Playwright storage-state JSON with a cookies array.
func ChatGptWebCookieHeader(raw string) string {
	s := strings.TrimSpace(raw)
	if s == "" {
		return ""
	}
	if strings.HasPrefix(strings.ToLower(s), "cookie:") {
		s = strings.TrimSpace(s[len("cookie:"):])
	}
	if strings.HasPrefix(s, "[") {
		var entries []chatGptWebCookieEntry
		if err := json.Unmarshal([]byte(s), &entries); err == nil && len(entries) > 0 {
			if joined := joinChatGptWebCookieEntries(entries); joined != "" {
				return joined
			}
		}
	}
	if strings.HasPrefix(s, "{") {
		var state struct {
			Cookies []chatGptWebCookieEntry `json:"cookies"`
		}
		if err := json.Unmarshal([]byte(s), &state); err == nil && len(state.Cookies) > 0 {
			if joined := joinChatGptWebCookieEntries(state.Cookies); joined != "" {
				return joined
			}
		}
	}
	if !strings.Contains(s, "=") {
		return "__Secure-next-auth.session-token=" + s
	}
	return s
}

type chatGptWebError struct {
	Status  int
	Message string
}

func (e *chatGptWebError) Error() string { return e.Message }

func chatGptWebFail(status int, format string, args ...any) error {
	return &chatGptWebError{Status: status, Message: fmt.Sprintf(format, args...)}
}

func chatGptWebStatus(err error) int {
	if e, ok := err.(*chatGptWebError); ok && e.Status > 0 {
		return e.Status
	}
	return http.StatusBadGateway
}

func chatGptWebClient(req *Request) *http.Client {
	if req != nil && req.Client != nil {
		return req.Client
	}
	return http.DefaultClient
}

func chatGptWebOriginOf(raw string) string {
	parsed, err := url.Parse(strings.TrimSpace(raw))
	if err != nil || parsed.Scheme == "" || parsed.Host == "" {
		return ""
	}
	return parsed.Scheme + "://" + parsed.Host
}

func chatGptWebBase(req *Request) string {
	if req != nil && req.Config != nil && strings.TrimSpace(req.Config.BaseURL) != "" {
		if origin := chatGptWebOriginOf(req.Config.BaseURL); origin != "" {
			return origin
		}
	}
	return chatGptWebBaseURL
}

func chatGptWebCookie(req *Request) string {
	if req == nil {
		return ""
	}
	return ChatGptWebCookieHeader(req.APIKey)
}

func chatGptWebDo(ctx context.Context, client *http.Client, method, target string, headers map[string]string, body []byte, timeout time.Duration) (int, http.Header, []byte, error) {
	reqCtx := ctx
	var cancel context.CancelFunc
	if timeout > 0 {
		reqCtx, cancel = context.WithTimeout(ctx, timeout)
		defer cancel()
	}
	request, err := http.NewRequestWithContext(reqCtx, method, target, bytes.NewReader(body))
	if err != nil {
		return 0, nil, nil, err
	}
	for k, v := range headers {
		request.Header.Set(k, v)
	}
	resp, err := client.Do(request)
	if err != nil {
		return 0, nil, nil, err
	}
	defer resp.Body.Close()
	data, err := io.ReadAll(io.LimitReader(resp.Body, 32<<20))
	return resp.StatusCode, resp.Header, data, err
}

func chatGptWebAccessToken(ctx context.Context, client *http.Client, base, cookie, ua string) (string, error) {
	headers := map[string]string{
		"User-Agent": ua,
		"Accept":     "application/json",
		"Cookie":     cookie,
	}
	status, _, body, err := chatGptWebDo(ctx, client, http.MethodGet, base+"/api/auth/session", headers, nil, 30*time.Second)
	if err != nil {
		return "", err
	}
	if status == http.StatusUnauthorized || status == http.StatusForbidden {
		return "", chatGptWebFail(http.StatusUnauthorized, "ChatGPT session is not signed in (HTTP %d)", status)
	}
	if status != http.StatusOK {
		return "", chatGptWebFail(http.StatusBadGateway, "ChatGPT session unavailable (HTTP %d)", status)
	}
	var payload struct {
		AccessToken string `json:"accessToken"`
	}
	if err := json.Unmarshal(body, &payload); err != nil || payload.AccessToken == "" {
		return "", chatGptWebFail(http.StatusUnauthorized, "ChatGPT session has no access token")
	}
	return payload.AccessToken, nil
}

func chatGptWebAuthHeaders(cookie, ua, accessToken string, sentinel map[string]string) map[string]string {
	headers := map[string]string{
		"Authorization": "Bearer " + accessToken,
		"User-Agent":    ua,
	}
	if cookie != "" {
		headers["Cookie"] = cookie
	}
	for k, v := range sentinel {
		headers[k] = v
	}
	return headers
}

func chatGptWebJSONPost(ctx context.Context, client *http.Client, target string, headers map[string]string, payload any, timeout time.Duration) (int, []byte, error) {
	body, err := json.Marshal(payload)
	if err != nil {
		return 0, nil, err
	}
	h := make(map[string]string, len(headers)+2)
	for k, v := range headers {
		h[k] = v
	}
	h["Content-Type"] = "application/json"
	h["Accept"] = "application/json"
	status, _, resp, err := chatGptWebDo(ctx, client, http.MethodPost, target, h, body, timeout)
	return status, resp, err
}

func chatGptWebSentinelHash(input string) string {
	h := uint32(0x811c9dc5)
	for _, code := range utf16.Encode([]rune(input)) {
		h ^= uint32(code)
		h *= 0x1000193
	}
	h ^= h >> 16
	h *= 0x85ebca6b
	h ^= h >> 13
	h *= 0xc2b2ae35
	h ^= h >> 16
	return fmt.Sprintf("%08x", h)
}

var (
	chatGptWebScriptCandidates = []string{
		"https://chatgpt.com/cdn/assets/685809.dec86dcdc1.js",
		"https://chatgpt.com/cdn/assets/399565.a1117ca8b4.js",
	}
	chatGptWebDocumentKeys  = []string{"cookie", "domain", "readyState", "title", "URL", "charset", "location"}
	chatGptWebWindowKeys    = []string{"caches", "crypto", "fetch", "indexedDB", "localStorage", "origin"}
	chatGptWebNavPrototypes = []string{"userAgent", "language", "hardwareConcurrency"}
)

func chatGptWebPick(list []string, index int) string {
	if len(list) == 0 {
		return ""
	}
	return list[index%len(list)]
}

func chatGptWebFingerprint(userAgent string) []any {
	now := time.Now().UTC().Format(time.RFC1123)
	seed := int(time.Now().UnixNano() & 0x7fffffff)
	return []any{
		2080,
		now,
		nil,
		0,
		userAgent,
		chatGptWebPick(chatGptWebScriptCandidates, seed),
		nil,
		"en-US",
		"en-US,en",
		0,
		chatGptWebPick(chatGptWebNavPrototypes, seed/3) + "−" + userAgent,
		chatGptWebPick(chatGptWebDocumentKeys, seed/5),
		chatGptWebPick(chatGptWebWindowKeys, seed/7),
		0,
		randomUUID(),
		"",
		8,
		0,
		0, 0, 0, 0, 0, 0, 0,
	}
}

func chatGptWebEncodeFingerprint(slots []any) string {
	encoded, _ := json.Marshal(slots)
	return base64.StdEncoding.EncodeToString(encoded)
}

func chatGptWebPrepareToken(userAgent string) string {
	slots := chatGptWebFingerprint(userAgent)
	slots[3] = 1
	slots[9] = 0
	return "gAAAAAC" + chatGptWebEncodeFingerprint(slots)
}

func chatGptWebSolveProof(seed, difficulty, userAgent string) (string, error) {
	if seed == "" || difficulty == "" {
		return "", fmt.Errorf("ChatGPT sentinel asked for proof of work without seed/difficulty")
	}
	started := time.Now()
	for counter := 0; counter < 500000; counter++ {
		slots := chatGptWebFingerprint(userAgent)
		slots[3] = counter
		slots[9] = time.Since(started).Milliseconds()
		encoded := chatGptWebEncodeFingerprint(slots)
		if chatGptWebSentinelHash(seed + encoded)[:len(difficulty)] <= difficulty {
			return "gAAAAAB" + encoded + "~S", nil
		}
	}
	return "", fmt.Errorf("ChatGPT sentinel proof of work exhausted its iteration budget")
}

func chatGptWebSentinelHeaders(ctx context.Context, client *http.Client, base, accessToken, ua string) (map[string]string, error) {
	auth := map[string]string{
		"Authorization": "Bearer " + accessToken,
		"User-Agent":    ua,
	}
	prepHeaders := map[string]string{
		"Authorization":         auth["Authorization"],
		"User-Agent":            auth["User-Agent"],
		chatGptWebPrepareHeader: chatGptWebPrepareToken(ua),
	}
	status, body, err := chatGptWebJSONPost(ctx, client, base+"/backend-api/sentinel/chat-requirements/prepare", prepHeaders, map[string]any{}, 30*time.Second)
	if err != nil {
		return nil, err
	}
	if status != http.StatusOK {
		return nil, chatGptWebFail(http.StatusBadGateway, "ChatGPT sentinel prepare failed (HTTP %d) %s", status, strings.TrimSpace(string(body)))
	}
	var prepared struct {
		PrepareToken string `json:"prepare_token"`
	}
	if err := json.Unmarshal(body, &prepared); err != nil || prepared.PrepareToken == "" {
		return nil, chatGptWebFail(http.StatusBadGateway, "ChatGPT sentinel prepare returned no prepare_token")
	}
	reqHeaders := map[string]string{
		"Authorization":         auth["Authorization"],
		"User-Agent":            auth["User-Agent"],
		chatGptWebPrepareHeader: prepared.PrepareToken,
	}
	status, body, err = chatGptWebJSONPost(ctx, client, base+"/backend-api/sentinel/chat-requirements", reqHeaders, map[string]any{}, 30*time.Second)
	if err != nil {
		return nil, err
	}
	if status != http.StatusOK {
		return nil, chatGptWebFail(http.StatusBadGateway, "ChatGPT sentinel requirements failed (HTTP %d) %s", status, strings.TrimSpace(string(body)))
	}
	var requirements struct {
		Token       string `json:"token"`
		ProofOfWork *struct {
			Required   bool   `json:"required"`
			Seed       string `json:"seed"`
			Difficulty string `json:"difficulty"`
		} `json:"proofofwork"`
	}
	if err := json.Unmarshal(body, &requirements); err != nil {
		return nil, chatGptWebFail(http.StatusBadGateway, "ChatGPT sentinel requirements returned invalid JSON")
	}
	tokens := map[string]string{}
	if requirements.Token != "" {
		tokens[chatGptWebRequirementsHeader] = requirements.Token
	}
	if requirements.ProofOfWork != nil && requirements.ProofOfWork.Required {
		proof, err := chatGptWebSolveProof(requirements.ProofOfWork.Seed, requirements.ProofOfWork.Difficulty, ua)
		if err != nil {
			return nil, chatGptWebFail(http.StatusBadGateway, "%v", err)
		}
		tokens[chatGptWebProofHeader] = proof
	}
	return tokens, nil
}

func chatGptWebFlattenMessages(messages []map[string]any) string {
	systemLines := []string{}
	lines := []string{}
	for _, message := range messages {
		role, _ := message["role"].(string)
		parts := []string{}
		switch content := message["content"].(type) {
		case string:
			parts = append(parts, content)
		case []any:
			for _, partAny := range content {
				switch part := partAny.(type) {
				case string:
					parts = append(parts, part)
				case map[string]any:
					if text, ok := part["text"].(string); ok {
						parts = append(parts, text)
					}
				}
			}
		}
		if calls, ok := message["tool_calls"].([]any); ok {
			for _, callAny := range calls {
				call, _ := callAny.(map[string]any)
				fn, _ := call["function"].(map[string]any)
				name, _ := fn["name"].(string)
				args := fn["arguments"]
				if raw, ok := args.(string); ok {
					var decoded any
					if json.Unmarshal([]byte(raw), &decoded) == nil {
						args = decoded
					}
				}
				if name != "" {
					payload, _ := json.Marshal(map[string]any{"name": name, "arguments": args})
					parts = append(parts, "<tool>"+string(payload)+"</tool>")
				}
			}
		}
		text := strings.TrimSpace(strings.Join(parts, "\n"))
		if text == "" {
			continue
		}
		switch strings.ToLower(role) {
		case "system", "developer":
			systemLines = append(systemLines, text)
		case "tool":
			id, _ := message["tool_call_id"].(string)
			if id != "" {
				lines = append(lines, "Tool result ("+id+"): "+text)
			} else {
				lines = append(lines, "Tool result: "+text)
			}
		case "assistant":
			lines = append(lines, "Assistant: "+text)
		default:
			lines = append(lines, text)
		}
	}
	all := append(systemLines, lines...)
	return strings.Join(all, "\n\n")
}

func chatGptWebFinishedText(document map[string]any) (string, string, bool) {
	mapping, _ := document["mapping"].(map[string]any)
	text := ""
	errorText := ""
	complete := false
	for _, nodeAny := range mapping {
		node, _ := nodeAny.(map[string]any)
		message, _ := node["message"].(map[string]any)
		if message == nil {
			continue
		}
		author, _ := message["author"].(map[string]any)
		role, _ := author["role"].(string)
		if strings.ToLower(role) != "assistant" {
			continue
		}
		metadata, _ := message["metadata"].(map[string]any)
		if completeNow, _ := metadata["is_complete"].(bool); completeNow {
			complete = true
		}
		content, _ := message["content"].(map[string]any)
		if contentType, _ := content["content_type"].(string); contentType == "text" {
			if parts, ok := content["parts"].([]any); ok {
				for _, part := range parts {
					if s, ok := part.(string); ok {
						text += s
					}
				}
			}
		}
		if isError, _ := metadata["is_error"].(bool); isError {
			if parts, ok := content["parts"].([]any); ok {
				for _, part := range parts {
					if s, ok := part.(string); ok {
						errorText += s
					}
				}
			}
		}
	}
	return text, errorText, complete
}

func chatGptWebRunTurn(ctx context.Context, client *http.Client, base, accessToken, cookie, ua, prompt string) (string, error) {
	sentinel, err := chatGptWebSentinelHeaders(ctx, client, base, accessToken, ua)
	if err != nil {
		return "", err
	}
	headers := chatGptWebAuthHeaders(cookie, ua, accessToken, sentinel)
	headers["Content-Type"] = "application/json"
	headers["Accept"] = "application/json"

	prepareBody := map[string]any{
		"action":               "next",
		"parent_message_id":    randomUUID(),
		"model":                "auto",
		"client_prepare_state": "success",
		"timezone_offset_min":  0,
		"timezone":             "UTC",
		"conversation_mode":    map[string]any{"kind": "primary_assistant"},
		"partial_query": map[string]any{
			"id":     randomUUID(),
			"author": map[string]any{"role": "user"},
			"content": map[string]any{
				"content_type": "text",
				"parts":        []string{prompt},
			},
		},
		"supports_buffering":     true,
		"supported_encodings":    []string{"v1"},
		"client_contextual_info": map[string]any{"app_name": "chatgpt.com"},
	}
	status, body, err := chatGptWebJSONPost(ctx, client, base+"/backend-api/f/conversation/prepare", headers, prepareBody, 60*time.Second)
	if err != nil {
		return "", err
	}
	if status != http.StatusOK {
		return "", chatGptWebFail(http.StatusBadGateway, "ChatGPT prepare failed (HTTP %d) %s", status, strings.TrimSpace(string(body)))
	}
	var prepared struct {
		ConduitToken string `json:"conduit_token"`
	}
	_ = json.Unmarshal(body, &prepared)

	conversationHeaders := map[string]string{}
	for k, v := range headers {
		conversationHeaders[k] = v
	}
	conversationHeaders["Accept"] = "text/event-stream"
	conversationHeaders["X-Conduit-Token"] = prepared.ConduitToken
	conversationHeaders["X-Oai-Turn-Trace-Id"] = randomUUID()
	conversationBody := map[string]any{
		"action": "next",
		"messages": []any{map[string]any{
			"id":          randomUUID(),
			"author":      map[string]any{"role": "user"},
			"create_time": float64(time.Now().UnixNano()) / 1e9,
			"content": map[string]any{
				"content_type": "text",
				"parts":        []string{prompt},
			},
			"metadata": map[string]any{
				"serialization_metadata": map[string]any{"custom_symbol_offsets": []any{}},
			},
		}},
		"parent_message_id":        randomUUID(),
		"model":                    "auto",
		"client_prepare_state":     "sent",
		"timezone_offset_min":      0,
		"timezone":                 "UTC",
		"conversation_mode":        map[string]any{"kind": "primary_assistant"},
		"enable_message_followups": true,
		"supports_buffering":       true,
		"supported_encodings":      []string{"v1"},
		"client_contextual_info":   map[string]any{"app_name": "chatgpt.com"},
		"force_parallel_switch":    "auto",
	}
	encodedConversation, _ := json.Marshal(conversationBody)
	status, _, sseBody, err := chatGptWebDo(ctx, client, http.MethodPost, base+"/backend-api/f/conversation", conversationHeaders, encodedConversation, chatGptWebSSEDeadline+15*time.Second)
	if err != nil {
		return "", err
	}
	if status != http.StatusOK {
		return "", chatGptWebFail(http.StatusBadGateway, "ChatGPT conversation failed (HTTP %d)", status)
	}
	match := chatGptWebConversation.FindSubmatch(sseBody)
	if len(match) < 2 {
		return "", chatGptWebFail(http.StatusBadGateway, "ChatGPT conversation produced no conversation id")
	}
	conversationID := string(match[1])
	started := time.Now()
	for time.Since(started) <= chatGptWebPollTimeout {
		if ctx.Err() != nil {
			return "", ctx.Err()
		}
		pollHeaders := map[string]string{
			"Authorization": "Bearer " + accessToken,
			"User-Agent":    ua,
			"Accept":        "application/json",
		}
		if cookie != "" {
			pollHeaders["Cookie"] = cookie
		}
		status, _, pollBody, err := chatGptWebDo(ctx, client, http.MethodGet, base+"/backend-api/conversation/"+conversationID, pollHeaders, nil, 30*time.Second)
		if err == nil && status == http.StatusOK {
			var document map[string]any
			if json.Unmarshal(pollBody, &document) == nil {
				text, errorText, complete := chatGptWebFinishedText(document)
				if complete {
					if strings.TrimSpace(text) == "" && strings.TrimSpace(errorText) != "" {
						return "", chatGptWebFail(http.StatusBadRequest, "ChatGPT refused the turn: %s", strings.TrimSpace(errorText))
					}
					return text, nil
				}
			}
		}
		select {
		case <-ctx.Done():
			return "", ctx.Err()
		case <-time.After(chatGptWebPollInterval):
		}
	}
	return "", chatGptWebFail(http.StatusGatewayTimeout, "ChatGPT chat turn timed out")
}

func chatGptWebEstimateUsage(prompt, completion string) map[string]any {
	in := len(prompt)/4 + 1
	out := len(completion)/4 + 1
	return map[string]any{
		"prompt_tokens":     in,
		"completion_tokens": out,
		"total_tokens":      in + out,
	}
}

func chatGptWebWriteJSON(w http.ResponseWriter, req *Request, model, text string) error {
	usage := chatGptWebEstimateUsage("", text)
	body := map[string]any{
		"id":      "chatcmpl-chatgpt-web-" + randomUUID(),
		"object":  "chat.completion",
		"created": time.Now().Unix(),
		"model":   model,
		"choices": []map[string]any{{
			"index":         0,
			"message":       map[string]any{"role": "assistant", "content": text},
			"finish_reason": "stop",
		}},
		"usage": usage,
	}
	encoded, err := json.Marshal(body)
	if err != nil {
		return err
	}
	return jsonResponse(req.Ctx, w, bytes.NewReader(encoded), req.TranslateResp, req.ResponseBuf)
}

// ForwardChatGptWeb routes a chat completion through chatgpt.com's web
// conversation endpoint. It uses the plain-HTTP Sentinel/PoW path; a Turnstile
// challenge is reported as an upstream error rather than silently bypassed.
func ForwardChatGptWeb(w http.ResponseWriter, req *Request) error {
	var body struct {
		Model    string           `json:"model"`
		Messages []map[string]any `json:"messages"`
		Stream   bool             `json:"stream"`
	}
	if err := json.Unmarshal(req.Body, &body); err != nil {
		return proxy.UpstreamFailure(http.StatusBadRequest, "chatgpt-web: parse request: "+err.Error())
	}
	if len(body.Messages) == 0 {
		return proxy.UpstreamFailure(http.StatusBadRequest, "chatgpt-web received an empty messages array")
	}
	prompt := chatGptWebFlattenMessages(body.Messages)
	if strings.TrimSpace(prompt) == "" {
		return proxy.UpstreamFailure(http.StatusBadRequest, "chatgpt-web received a request with no text content")
	}
	cookie := chatGptWebCookie(req)
	if cookie == "" {
		return proxy.UpstreamFailure(http.StatusUnauthorized, "chatgpt-web: paste the chatgpt.com cookie header (__Secure-next-auth.session-token)")
	}
	client := chatGptWebClient(req)
	base := chatGptWebBase(req)
	ua := chatGptWebUserAgent
	if req.ConnData != nil {
		if custom, ok := req.ConnData["customUserAgent"].(string); ok && strings.TrimSpace(custom) != "" {
			ua = strings.TrimSpace(custom)
		}
	}
	ctx := req.Ctx
	if ctx == nil {
		ctx = context.Background()
	}
	accessToken, err := chatGptWebAccessToken(ctx, client, base, cookie, ua)
	if err != nil {
		return proxy.UpstreamFailure(chatGptWebStatus(err), "chatgpt-web: "+err.Error())
	}
	text, err := chatGptWebRunTurn(ctx, client, base, accessToken, cookie, ua, prompt)
	if err != nil {
		return proxy.UpstreamFailure(chatGptWebStatus(err), "chatgpt-web: "+err.Error())
	}
	model := strings.TrimSpace(body.Model)
	if model == "" {
		model = strings.TrimSpace(req.ModelName)
	}
	if model == "" {
		model = "gpt-5-6"
	}
	if i := strings.LastIndex(model, "/"); i >= 0 {
		model = model[i+1:]
	}
	usage := chatGptWebEstimateUsage(prompt, text)
	if req.IsStream || body.Stream {
		emitter := newGeminiWebEmitter(w, req, model)
		emitter.id = "chatcmpl-chatgpt-web-" + randomUUID()
		emitter.sessionKey = fmt.Sprintf("chatgpt-web-stream-%d", time.Now().UnixNano())
		if err := emitter.emitContentDelta(text); err != nil {
			return err
		}
		return emitter.finish(usage)
	}
	return chatGptWebWriteJSON(w, req, model, text)
}
