package executor

import (
	"context"
	"encoding/base64"
	"fmt"
	"net/http"
	"regexp"
	"strings"
	"time"

	json "encoding/json/v2"

	"panrouter/proxy/internal/providers"
)

// ChatGptWebImageResult is one generated image from ChatGPT Web.
type ChatGptWebImageResult struct {
	B64  string
	Mime string
}

var (
	chatGptWebImageConversation = regexp.MustCompile(`"conversation_id"\s*:\s*"([0-9a-f-]{36})"`)
	chatGptWebFileServiceRE     = regexp.MustCompile(`file-service://([A-Za-z0-9_-]+)`)
	chatGptWebFileIDRE          = regexp.MustCompile(`\bfile_00000000[a-f0-9]{24}\b`)
	chatGptWebSedimentRE        = regexp.MustCompile(`sediment://([A-Za-z0-9_-]+)`)
	chatGptWebPolicyRE          = regexp.MustCompile(`(?i)(content policy|violat(?:es|ed|ion)|can't create|cannot create|i can't generate|i cannot generate|not able to create|unable to create|safety)`)
	chatGptWebImageQuotaRE      = regexp.MustCompile(`(?i)(ChatGPTAgentToolRateLimitException|Free plan limit for image generation)`)
	chatGptWebIsErrorRE         = regexp.MustCompile(`"is_error"\s*:\s*true`)
)

func chatGptWebCollectIDs(text string, fileIDs, sedimentIDs *[]string) {
	add := func(list *[]string, value string) {
		if value == "" {
			return
		}
		for _, existing := range *list {
			if existing == value {
				return
			}
		}
		*list = append(*list, value)
	}
	for _, match := range chatGptWebFileServiceRE.FindAllStringSubmatch(text, -1) {
		add(fileIDs, match[1])
	}
	for _, match := range chatGptWebFileIDRE.FindAllString(text, -1) {
		add(fileIDs, match)
	}
	for _, match := range chatGptWebSedimentRE.FindAllStringSubmatch(text, -1) {
		add(sedimentIDs, match[1])
	}
}

func chatGptWebImageConversationRun(ctx context.Context, client *http.Client, base, accessToken, cookie, ua, prompt, size string, headers map[string]string) (string, []string, []string, error) {
	prepareBody := map[string]any{
		"action":                "next",
		"fork_from_shared_post": false,
		"parent_message_id":     randomUUID(),
		"model":                 "auto",
		"client_prepare_state":  "success",
		"timezone_offset_min":   0,
		"timezone":              "UTC",
		"conversation_mode":     map[string]any{"kind": "primary_assistant"},
		"system_hints":          []string{"picture_v2"},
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
		return "", nil, nil, err
	}
	if status != http.StatusOK {
		return "", nil, nil, chatGptWebFail(status, "ChatGPT prepare failed (HTTP %d) %s", status, strings.TrimSpace(string(body)))
	}
	var prepared struct {
		ConduitToken string `json:"conduit_token"`
	}
	_ = json.Unmarshal(body, &prepared)
	text := prompt
	if strings.TrimSpace(size) != "" {
		text += " (aspect ratio " + strings.TrimSpace(size) + ")"
	}
	convHeaders := map[string]string{}
	for k, v := range headers {
		convHeaders[k] = v
	}
	convHeaders["Accept"] = "text/event-stream"
	convHeaders["X-Conduit-Token"] = prepared.ConduitToken
	convHeaders["X-Oai-Turn-Trace-Id"] = randomUUID()
	convBody := map[string]any{
		"action": "next",
		"messages": []any{map[string]any{
			"id":          randomUUID(),
			"author":      map[string]any{"role": "user"},
			"create_time": float64(time.Now().UnixNano()) / 1e9,
			"content": map[string]any{
				"content_type": "text",
				"parts":        []string{text},
			},
			"metadata": map[string]any{
				"developer_mode_connector_ids": []any{},
				"selected_github_repos":        []any{},
				"selected_all_github_repos":    false,
				"system_hints":                 []string{"picture_v2"},
				"serialization_metadata":       map[string]any{"custom_symbol_offsets": []any{}},
			},
		}},
		"parent_message_id":        randomUUID(),
		"model":                    "auto",
		"client_prepare_state":     "sent",
		"timezone_offset_min":      0,
		"timezone":                 "UTC",
		"conversation_mode":        map[string]any{"kind": "primary_assistant"},
		"enable_message_followups": true,
		"system_hints":             []string{"picture_v2"},
		"supports_buffering":       true,
		"supported_encodings":      []string{"v1"},
		"client_contextual_info": map[string]any{
			"is_dark_mode":      false,
			"time_since_loaded": 1200,
			"page_height":       1072,
			"page_width":        1724,
			"pixel_ratio":       1.2,
			"screen_height":     1440,
			"screen_width":      2560,
			"app_name":          "chatgpt.com",
		},
		"paragen_cot_summary_display_override": "allow",
		"force_parallel_switch":                "auto",
	}
	encoded, _ := json.Marshal(convBody)
	status, _, sseBody, err := chatGptWebDo(ctx, client, http.MethodPost, base+"/backend-api/f/conversation", convHeaders, encoded, chatGptWebSSEDeadline+15*time.Second)
	if err != nil {
		return "", nil, nil, err
	}
	if status != http.StatusOK {
		return "", nil, nil, chatGptWebFail(status, "ChatGPT conversation failed (HTTP %d)", status)
	}
	conversationID := ""
	if match := chatGptWebImageConversation.FindSubmatch(sseBody); len(match) >= 2 {
		conversationID = string(match[1])
	}
	var fileIDs, sedimentIDs []string
	chatGptWebCollectIDs(string(sseBody), &fileIDs, &sedimentIDs)
	return conversationID, fileIDs, sedimentIDs, nil
}

func chatGptWebPollImageIDs(ctx context.Context, client *http.Client, base, accessToken, cookie, ua, conversationID string, fileIDs, sedimentIDs []string) ([]string, []string, error) {
	started := time.Now()
	headers := map[string]string{
		"Authorization": "Bearer " + accessToken,
		"User-Agent":    ua,
		"Accept":        "application/json",
	}
	if cookie != "" {
		headers["Cookie"] = cookie
	}
	for time.Since(started) <= chatGptWebImageTimeout {
		if ctx.Err() != nil {
			return nil, nil, ctx.Err()
		}
		status, _, body, err := chatGptWebDo(ctx, client, http.MethodGet, base+"/backend-api/conversation/"+conversationID, headers, nil, 30*time.Second)
		if err == nil && status == http.StatusOK {
			text := string(body)
			chatGptWebCollectIDs(text, &fileIDs, &sedimentIDs)
			if len(fileIDs) > 0 || len(sedimentIDs) > 0 {
				filtered := fileIDs[:0]
				for _, id := range fileIDs {
					if id != "file_upload" {
						filtered = append(filtered, id)
					}
				}
				return filtered, sedimentIDs, nil
			}
			if chatGptWebPolicyRE.MatchString(text) && chatGptWebIsErrorRE.MatchString(text) {
				return nil, nil, chatGptWebFail(http.StatusBadRequest, "ChatGPT refused the image request (content policy)")
			}
			if chatGptWebImageQuotaRE.MatchString(text) {
				return nil, nil, chatGptWebFail(http.StatusTooManyRequests, "ChatGPT account has hit its image generation quota")
			}
		}
		select {
		case <-ctx.Done():
			return nil, nil, ctx.Err()
		case <-time.After(chatGptWebImagePoll):
		}
	}
	return nil, nil, chatGptWebFail(http.StatusGatewayTimeout, "ChatGPT image generation timed out")
}

func chatGptWebDownloadURL(ctx context.Context, client *http.Client, target string, headers map[string]string) ([]byte, string, error) {
	status, respHeaders, body, err := chatGptWebDo(ctx, client, http.MethodGet, target, headers, nil, 90*time.Second)
	if err != nil {
		return nil, "", err
	}
	if status != http.StatusOK {
		return nil, "", chatGptWebFail(http.StatusBadGateway, "ChatGPT file download failed (HTTP %d)", status)
	}
	mime := strings.TrimSpace(strings.Split(respHeaders.Get("Content-Type"), ";")[0])
	if mime == "" {
		mime = "image/png"
	}
	return body, mime, nil
}

func chatGptWebDownloadGeneratedImage(ctx context.Context, client *http.Client, base, accessToken, cookie, ua, conversationID string, fileIDs, sedimentIDs []string) (ChatGptWebImageResult, error) {
	headers := map[string]string{
		"Authorization": "Bearer " + accessToken,
		"User-Agent":    ua,
		"Accept":        "application/json",
	}
	if cookie != "" {
		headers["Cookie"] = cookie
	}
	download := func(metaURL string) (ChatGptWebImageResult, error) {
		status, _, body, err := chatGptWebDo(ctx, client, http.MethodGet, metaURL, headers, nil, 60*time.Second)
		if err != nil {
			return ChatGptWebImageResult{}, err
		}
		if status != http.StatusOK {
			return ChatGptWebImageResult{}, chatGptWebFail(http.StatusBadGateway, "ChatGPT file metadata failed (HTTP %d)", status)
		}
		var meta struct {
			DownloadURL string `json:"download_url"`
			URL         string `json:"url"`
		}
		if json.Unmarshal(body, &meta) != nil {
			return ChatGptWebImageResult{}, chatGptWebFail(http.StatusBadGateway, "ChatGPT file metadata returned invalid JSON")
		}
		target := meta.DownloadURL
		if target == "" {
			target = meta.URL
		}
		if target == "" {
			return ChatGptWebImageResult{}, chatGptWebFail(http.StatusBadGateway, "ChatGPT file metadata carried no URL")
		}
		data, mime, err := chatGptWebDownloadURL(ctx, client, target, headers)
		if err != nil {
			return ChatGptWebImageResult{}, err
		}
		return ChatGptWebImageResult{B64: base64.StdEncoding.EncodeToString(data), Mime: mime}, nil
	}
	for _, fileID := range fileIDs {
		if result, err := download(base + "/backend-api/files/" + fileID + "/download"); err == nil {
			return result, nil
		}
	}
	for _, sedimentID := range sedimentIDs {
		if result, err := download(base + "/backend-api/conversation/" + conversationID + "/attachment/" + sedimentID + "/download"); err == nil {
			return result, nil
		}
	}
	return ChatGptWebImageResult{}, chatGptWebFail(http.StatusBadGateway, "ChatGPT image generation produced no downloadable file")
}

// GenerateChatGptWebImage runs ChatGPT's picture_v2 flow over plain HTTP.
func GenerateChatGptWebImage(ctx context.Context, reference *http.Client, cfg *providers.ProviderConfig, apiKey, prompt, size string, n int) ([]ChatGptWebImageResult, error) {
	prompt = strings.TrimSpace(prompt)
	if prompt == "" {
		return nil, fmt.Errorf("ChatGPT image generation requires a prompt")
	}
	cookie := ChatGptWebCookieHeader(apiKey)
	if cookie == "" {
		return nil, chatGptWebFail(http.StatusUnauthorized, "ChatGPT image generation requires a cookie")
	}
	if n < 1 {
		n = 1
	}
	if n > 4 {
		n = 4
	}
	client := reference
	if client == nil {
		client = http.DefaultClient
	}
	base := chatGptWebBaseURL
	if cfg != nil && strings.TrimSpace(cfg.BaseURL) != "" {
		if origin := chatGptWebOriginOf(cfg.BaseURL); origin != "" {
			base = origin
		}
	}
	ua := chatGptWebUserAgent
	accessToken, err := chatGptWebAccessToken(ctx, client, base, cookie, ua)
	if err != nil {
		return nil, err
	}
	results := make([]ChatGptWebImageResult, 0, n)
	for i := 0; i < n; i++ {
		sentinel, err := chatGptWebSentinelHeaders(ctx, client, base, accessToken, ua)
		if err != nil {
			return nil, err
		}
		headers := chatGptWebAuthHeaders(cookie, ua, accessToken, sentinel)
		headers["Content-Type"] = "application/json"
		conversationID, fileIDs, sedimentIDs, err := chatGptWebImageConversationRun(ctx, client, base, accessToken, cookie, ua, prompt, size, headers)
		if err != nil {
			return nil, err
		}
		if conversationID == "" && len(fileIDs) == 0 && len(sedimentIDs) == 0 {
			return nil, chatGptWebFail(http.StatusBadGateway, "ChatGPT image conversation produced no conversation id")
		}
		if len(fileIDs) == 0 && len(sedimentIDs) == 0 {
			fileIDs, sedimentIDs, err = chatGptWebPollImageIDs(ctx, client, base, accessToken, cookie, ua, conversationID, fileIDs, sedimentIDs)
			if err != nil {
				return nil, err
			}
		}
		result, err := chatGptWebDownloadGeneratedImage(ctx, client, base, accessToken, cookie, ua, conversationID, fileIDs, sedimentIDs)
		if err != nil {
			return nil, err
		}
		results = append(results, result)
	}
	return results, nil
}
