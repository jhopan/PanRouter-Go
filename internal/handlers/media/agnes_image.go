package media

import (
	"bytes"
	"context"
	json "encoding/json/v2"
	"errors"
	"fmt"
	"io"
	"net/http"
	"strings"
	"time"

	"panrouter/proxy/internal/handlers/chat"
	"panrouter/proxy/internal/handlerutil"
)

type agnesImageError struct {
	status  int
	message string
}

func (e *agnesImageError) Error() string { return e.message }

func agnesImageFail(status int, format string, args ...any) *agnesImageError {
	return &agnesImageError{status: status, message: fmt.Sprintf(format, args...)}
}

func agnesImageErrorStatus(err error, fallback int) int {
	var ie *agnesImageError
	if errors.As(err, &ie) && ie.status > 0 {
		return ie.status
	}
	return fallback
}

// handleAgnesImage serves /v1/images/generations for Agnes image models.
// Agnes requires size and puts image inputs and response_format inside
// extra_body (top-level response_format is rejected), so the body is
// normalized before it is forwarded to https://apihub.agnes-ai.com/v1/images/generations.
func (h *MediaHandler) handleAgnesImage(w http.ResponseWriter, r *http.Request, body []byte, modelInfo *chat.ModelInfo) error {
	var req map[string]any
	if err := json.Unmarshal(body, &req); err != nil || req == nil {
		return agnesImageFail(http.StatusBadRequest, "invalid JSON body")
	}

	prompt, _ := req["prompt"].(string)
	prompt = strings.TrimSpace(prompt)
	if prompt == "" {
		return agnesImageFail(http.StatusBadRequest, "missing required field: prompt")
	}

	model := strings.TrimSpace(modelInfo.Model)
	if model == "" {
		model, _ = req["model"].(string)
		model = strings.TrimSpace(model)
		model = strings.TrimPrefix(model, "agnes/")
		model = strings.TrimPrefix(model, "agnes-ai/")
	}
	if model == "" {
		model = "agnes-image-2.5-flash"
	}

	size, _ := req["size"].(string)
	size = agnesImageSize(size, model)

	payload := map[string]any{
		"model":  model,
		"prompt": prompt,
		"size":   size,
	}
	if ratio, _ := req["ratio"].(string); strings.TrimSpace(ratio) != "" {
		payload["ratio"] = strings.TrimSpace(ratio)
	}

	extra := map[string]any{}
	if eb, ok := req["extra_body"].(map[string]any); ok {
		for k, v := range eb {
			extra[k] = v
		}
	}
	if rf, ok := req["response_format"].(string); ok && strings.TrimSpace(rf) != "" {
		extra["response_format"] = strings.TrimSpace(rf)
	}
	if rf, _ := extra["response_format"].(string); rf == "b64_json" {
		payload["return_base64"] = true
	}
	if rb, ok := req["return_base64"].(bool); ok {
		payload["return_base64"] = rb
	}
	if images := agnesImageInputs(req, extra); len(images) > 0 {
		extra["image"] = images
	}
	if len(extra) > 0 {
		payload["extra_body"] = extra
	}

	conn, connData, err := h.ChatH.GetBestConnectionWithContext(r.Context(), modelInfo.Provider, modelInfo.ConnectionID, nil, modelInfo.Model)
	if err != nil || connData == nil {
		return agnesImageFail(http.StatusNotFound, "%s", mediaConnectionError(err, modelInfo.Provider))
	}
	providerCfg, err := h.ChatH.GetProviderConfig(modelInfo.Provider, connData)
	if err != nil {
		return agnesImageFail(http.StatusInternalServerError, "%v", err)
	}
	apiKey := chat.ExtractAPIKey(connData)
	if apiKey == "" {
		return agnesImageFail(http.StatusUnauthorized, "no API key found")
	}
	client, err := h.ChatH.GetClientForConnection(connData)
	if err != nil {
		return agnesImageFail(http.StatusBadGateway, "%v", err)
	}

	target := agnesVideoBaseURL(providerCfg.BaseURL, connData.BaseURL) + "/v1/images/generations"
	if connData.BaseURL == "" && providerCfg.ImageURL != "" {
		target = providerCfg.ImageURL
	}
	encoded, err := json.Marshal(payload)
	if err != nil {
		return agnesImageFail(http.StatusInternalServerError, "encode request: %v", err)
	}

	ctx, cancel := context.WithTimeout(r.Context(), 5*time.Minute)
	defer cancel()
	upstreamReq, err := http.NewRequestWithContext(ctx, http.MethodPost, target, bytes.NewReader(encoded))
	if err != nil {
		return agnesImageFail(http.StatusInternalServerError, "create request: %v", err)
	}
	upstreamReq.Header.Set("Content-Type", "application/json")
	handlerutil.SetAuthHeader(upstreamReq, apiKey, providerCfg.AuthHeader, providerCfg.AuthScheme)
	for k, v := range providerCfg.StaticHeaders {
		if upstreamReq.Header.Get(k) == "" {
			upstreamReq.Header.Set(k, v)
		}
	}
	resp, err := client.Do(upstreamReq)
	if err != nil {
		return agnesImageFail(http.StatusBadGateway, "agnes image request failed: %v", err)
	}
	defer func() { _ = resp.Body.Close() }()
	raw, err := io.ReadAll(io.LimitReader(resp.Body, 100<<20))
	if err != nil {
		return agnesImageFail(http.StatusBadGateway, "read agnes image reply: %v", err)
	}
	if resp.StatusCode >= 400 {
		return agnesImageFail(resp.StatusCode, "agnes image failed: %s", firstN(strings.TrimSpace(string(raw)), 300))
	}
	if h.Repo != nil && conn != nil {
		_ = h.Repo.UpdateConnectionLastUsed(conn.ID)
	}
	contentType := resp.Header.Get("Content-Type")
	if contentType == "" {
		contentType = "application/json"
	}
	w.Header().Set("Content-Type", contentType)
	w.WriteHeader(resp.StatusCode)
	_, _ = w.Write(raw)
	return nil
}

// agnesImageSize maps empty/OpenAI "auto" sizes to an Agnes-supported value
// (1K..4K or WIDTHxHEIGHT) and normalizes lowercase tier suffixes.
func agnesImageSize(raw, model string) string {
	size := strings.TrimSpace(raw)
	if size == "" || strings.EqualFold(size, "auto") {
		if strings.HasPrefix(model, "agnes-image-2.0") {
			return "1024x1024"
		}
		return "1K"
	}
	if len(size) == 2 && (size[1] == 'k' || size[1] == 'K') && size[0] >= '1' && size[0] <= '4' {
		return strings.ToUpper(size)
	}
	return size
}

func agnesImageInputs(req, extra map[string]any) []string {
	var out []string
	add := func(v any) {
		switch value := v.(type) {
		case string:
			if s := strings.TrimSpace(value); s != "" {
				out = append(out, s)
			}
		case []any:
			for _, item := range value {
				if s, ok := item.(string); ok && strings.TrimSpace(s) != "" {
					out = append(out, strings.TrimSpace(s))
				}
			}
		case []string:
			for _, s := range value {
				if strings.TrimSpace(s) != "" {
					out = append(out, strings.TrimSpace(s))
				}
			}
		}
	}
	add(extra["image"])
	add(req["image"])
	add(req["images"])
	add(req["reference_images"])
	return out
}
