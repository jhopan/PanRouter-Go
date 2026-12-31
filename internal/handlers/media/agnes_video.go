package media

import (
	"bytes"
	"context"
	json "encoding/json/v2"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"time"

	"panrouter/proxy/internal/handlers/chat"
	"panrouter/proxy/internal/handlerutil"
	"panrouter/proxy/internal/log"
)

const (
	agnesVideoMinSeconds     = 4
	agnesVideoMaxSeconds     = 12
	agnesVideoDefaultSeconds = 5
)

var (
	agnesVideoPollInterval     = 15 * time.Second
	agnesVideoMaxWait          = 10 * time.Minute
	agnesVideoCreateRetries    = 3
	agnesVideoCreateRetryDelay = 5 * time.Second
)

type agnesVideoError struct {
	status  int
	message string
}

func (e *agnesVideoError) Error() string { return e.message }

func agnesVideoFail(status int, format string, args ...any) *agnesVideoError {
	return &agnesVideoError{status: status, message: fmt.Sprintf(format, args...)}
}

func agnesVideoErrorStatus(err error, fallback int) int {
	var ve *agnesVideoError
	if errors.As(err, &ve) && ve.status > 0 {
		return ve.status
	}
	return fallback
}

func writeAgnesVideoError(w http.ResponseWriter, err error) {
	status := agnesVideoErrorStatus(err, http.StatusBadGateway)
	handlerutil.WriteJSONError(w, status, err.Error())
}

type agnesVideoTask struct {
	ID       string `json:"id"`
	TaskID   string `json:"task_id"`
	VideoID  string `json:"video_id"`
	Model    string `json:"model"`
	Status   string `json:"status"`
	Progress int    `json:"progress"`
	URL      string `json:"url"`
	Error    any    `json:"error"`
	Seconds  any    `json:"seconds"`
}

// handleAgnesVideo serves /v1/videos/generations for Agnes Video models.
// Agnes uses an async task API: POST /v1/videos creates the task, then
// GET /agnesapi?video_id=...&model_name=... polls it. The gateway polls until
// completion and returns the final URL in the OpenAI media shape.
func (h *MediaHandler) handleAgnesVideo(w http.ResponseWriter, r *http.Request, body []byte, modelInfo *chat.ModelInfo) error {
	var req struct {
		Model       string           `json:"model"`
		Prompt      string           `json:"prompt"`
		Seconds     any              `json:"seconds"`
		Size        string           `json:"size"`
		AspectRatio string           `json:"aspect_ratio"`
		Mode        string           `json:"mode"`
		Seed        *int             `json:"seed"`
		N           *int             `json:"n"`
		Image       string           `json:"image"`
		FirstFrame  string           `json:"first_frame"`
		LastFrame   string           `json:"last_frame"`
		Images      []string         `json:"images"`
		Audios      []string         `json:"audios"`
		Videos      []map[string]any `json:"videos"`
	}
	if err := json.Unmarshal(body, &req); err != nil {
		return agnesVideoFail(http.StatusBadRequest, "invalid JSON body")
	}
	prompt := strings.TrimSpace(req.Prompt)
	if prompt == "" {
		return agnesVideoFail(http.StatusBadRequest, "missing required field: prompt")
	}

	model := strings.TrimSpace(modelInfo.Model)
	if model == "" {
		model = strings.TrimSpace(req.Model)
		model = strings.TrimPrefix(model, "agnes/")
		model = strings.TrimPrefix(model, "agnes-ai/")
	}
	if model == "" {
		model = "agnes-video-2.5-flash"
	}

	mode := strings.ToLower(strings.TrimSpace(req.Mode))
	if mode == "" {
		switch {
		case strings.TrimSpace(req.FirstFrame) != "" || strings.TrimSpace(req.LastFrame) != "" || strings.TrimSpace(req.Image) != "":
			mode = "keyframe"
		case len(req.Images) > 0 || len(req.Audios) > 0 || len(req.Videos) > 0:
			mode = "reference"
		default:
			mode = "text"
		}
	}
	if mode != "text" && mode != "keyframe" && mode != "reference" {
		return agnesVideoFail(http.StatusBadRequest, "invalid mode %q: expected text, keyframe, or reference", mode)
	}

	size := strings.TrimSpace(req.Size)
	if size == "" {
		size = "720P"
	}
	aspectRatio := strings.TrimSpace(req.AspectRatio)
	if aspectRatio == "" {
		aspectRatio = "16:9"
	}

	payload := map[string]any{
		"model":        model,
		"prompt":       prompt,
		"seconds":      strconv.Itoa(agnesVideoSeconds(req.Seconds)),
		"mode":         mode,
		"size":         size,
		"aspect_ratio": aspectRatio,
	}
	if req.Seed != nil {
		payload["seed"] = *req.Seed
	}
	if req.N != nil && *req.N > 0 {
		payload["n"] = *req.N
	}
	switch mode {
	case "keyframe":
		firstFrame := strings.TrimSpace(req.FirstFrame)
		if firstFrame == "" {
			firstFrame = strings.TrimSpace(req.Image)
		}
		if firstFrame != "" {
			payload["first_frame"] = firstFrame
		}
		if lastFrame := strings.TrimSpace(req.LastFrame); lastFrame != "" {
			payload["last_frame"] = lastFrame
		}
	case "reference":
		if len(req.Images) > 0 {
			payload["images"] = req.Images
		}
		if len(req.Audios) > 0 {
			payload["audios"] = req.Audios
		}
		if len(req.Videos) > 0 {
			payload["videos"] = req.Videos
		}
	}

	conn, connData, err := h.ChatH.GetBestConnectionWithContext(r.Context(), modelInfo.Provider, modelInfo.ConnectionID, nil, modelInfo.Model)
	if err != nil || connData == nil {
		return agnesVideoFail(http.StatusNotFound, "%s", mediaConnectionError(err, modelInfo.Provider))
	}
	providerCfg, err := h.ChatH.GetProviderConfig(modelInfo.Provider, connData)
	if err != nil {
		return agnesVideoFail(http.StatusInternalServerError, "%v", err)
	}
	apiKey := chat.ExtractAPIKey(connData)
	if apiKey == "" {
		return agnesVideoFail(http.StatusUnauthorized, "no API key found")
	}
	client, err := h.ChatH.GetClientForConnection(connData)
	if err != nil {
		return agnesVideoFail(http.StatusBadGateway, "%v", err)
	}

	baseURL := agnesVideoBaseURL(providerCfg.BaseURL, connData.BaseURL)
	createURL := baseURL + "/v1/videos"
	createBody, err := json.Marshal(payload)
	if err != nil {
		return agnesVideoFail(http.StatusInternalServerError, "encode request: %v", err)
	}

	ctx, cancel := context.WithTimeout(r.Context(), agnesVideoMaxWait+time.Minute)
	defer cancel()

	var createRaw []byte
	for attempt := 1; attempt <= agnesVideoCreateRetries; attempt++ {
		createReq, err := http.NewRequestWithContext(ctx, http.MethodPost, createURL, bytes.NewReader(createBody))
		if err != nil {
			return agnesVideoFail(http.StatusInternalServerError, "create request: %v", err)
		}
		createReq.Header.Set("Content-Type", "application/json")
		handlerutil.SetAuthHeader(createReq, apiKey, providerCfg.AuthHeader, providerCfg.AuthScheme)
		for k, v := range providerCfg.StaticHeaders {
			if createReq.Header.Get(k) == "" {
				createReq.Header.Set(k, v)
			}
		}
		createResp, err := client.Do(createReq)
		if err != nil {
			if attempt < agnesVideoCreateRetries && ctx.Err() == nil {
				time.Sleep(agnesVideoCreateRetryDelay)
				continue
			}
			return agnesVideoFail(http.StatusBadGateway, "agnes video create failed: %v", err)
		}
		createRaw, _ = io.ReadAll(io.LimitReader(createResp.Body, 1<<20))
		_ = createResp.Body.Close()
		if createResp.StatusCode < 400 {
			break
		}
		rawText := strings.TrimSpace(string(createRaw))
		if attempt < agnesVideoCreateRetries && agnesVideoCreateRetryable(createResp.StatusCode, rawText) && ctx.Err() == nil {
			log.Warn("media", "agnes video create transient error, retrying", "attempt", attempt, "status", createResp.StatusCode)
			time.Sleep(agnesVideoCreateRetryDelay)
			continue
		}
		status := createResp.StatusCode
		if strings.Contains(rawText, "video_queue_full") {
			status = http.StatusTooManyRequests
		}
		return agnesVideoFail(status, "agnes video create failed: %s", firstN(rawText, 300))
	}
	var created agnesVideoTask
	if err := json.Unmarshal(createRaw, &created); err != nil {
		return agnesVideoFail(http.StatusBadGateway, "agnes video create returned invalid JSON: %v", err)
	}
	videoID := strings.TrimSpace(created.VideoID)
	if videoID == "" {
		videoID = strings.TrimSpace(created.ID)
	}
	if videoID == "" {
		videoID = strings.TrimSpace(created.TaskID)
	}
	if videoID == "" {
		return agnesVideoFail(http.StatusBadGateway, "agnes video create returned no task id")
	}
	if strings.EqualFold(created.Status, "completed") && created.URL != "" {
		if h.Repo != nil && conn != nil {
			_ = h.Repo.UpdateConnectionLastUsed(conn.ID)
		}
		return writeAgnesVideoJSON(w, model, videoID, created.URL)
	}

	pollURL := baseURL + "/agnesapi?video_id=" + url.QueryEscape(videoID) + "&model_name=" + url.QueryEscape(model)
	deadline := time.Now().Add(agnesVideoMaxWait)
	for {
		select {
		case <-ctx.Done():
			return agnesVideoFail(http.StatusGatewayTimeout, "agnes video generation timed out")
		case <-time.After(agnesVideoPollInterval):
		}
		if time.Now().After(deadline) {
			return agnesVideoFail(http.StatusGatewayTimeout, "agnes video generation timed out after %s", agnesVideoMaxWait)
		}
		pollReq, err := http.NewRequestWithContext(ctx, http.MethodGet, pollURL, nil)
		if err != nil {
			return agnesVideoFail(http.StatusInternalServerError, "create poll request: %v", err)
		}
		handlerutil.SetAuthHeader(pollReq, apiKey, providerCfg.AuthHeader, providerCfg.AuthScheme)
		for k, v := range providerCfg.StaticHeaders {
			if pollReq.Header.Get(k) == "" {
				pollReq.Header.Set(k, v)
			}
		}
		pollResp, err := client.Do(pollReq)
		if err != nil {
			if ctx.Err() != nil {
				return agnesVideoFail(http.StatusGatewayTimeout, "agnes video generation timed out")
			}
			log.Warn("media", "agnes video poll failed", "task", videoID, "error", err)
			continue
		}
		pollRaw, _ := io.ReadAll(io.LimitReader(pollResp.Body, 1<<20))
		_ = pollResp.Body.Close()
		if pollResp.StatusCode == http.StatusTooManyRequests || pollResp.StatusCode >= 500 {
			log.Warn("media", "agnes video poll transient error", "task", videoID, "status", pollResp.StatusCode)
			continue
		}
		if pollResp.StatusCode >= 400 {
			return agnesVideoFail(pollResp.StatusCode, "agnes video poll failed: %s", firstN(strings.TrimSpace(string(pollRaw)), 300))
		}
		var task agnesVideoTask
		if err := json.Unmarshal(pollRaw, &task); err != nil {
			log.Warn("media", "agnes video poll invalid JSON", "task", videoID, "error", err)
			continue
		}
		status := strings.ToLower(strings.TrimSpace(task.Status))
		if status == "completed" || status == "succeeded" || status == "success" {
			if strings.TrimSpace(task.URL) == "" {
				return agnesVideoFail(http.StatusBadGateway, "agnes video completed without a url")
			}
			if h.Repo != nil && conn != nil {
				_ = h.Repo.UpdateConnectionLastUsed(conn.ID)
			}
			return writeAgnesVideoJSON(w, model, videoID, task.URL)
		}
		if status == "failed" || status == "error" || status == "cancelled" || status == "canceled" {
			return agnesVideoFail(http.StatusBadGateway, "agnes video generation failed: %v", task.Error)
		}
	}
}

func agnesVideoCreateRetryable(status int, body string) bool {
	return status == http.StatusTooManyRequests || status >= 500 || strings.Contains(body, "video_queue_full")
}

func agnesVideoBaseURL(providerBase, connBase string) string {
	base := strings.TrimSpace(connBase)
	if base == "" {
		base = strings.TrimSpace(providerBase)
	}
	base = strings.TrimRight(base, "/")
	base = strings.TrimSuffix(base, "/chat/completions")
	base = strings.TrimSuffix(base, "/messages")
	base = strings.TrimSuffix(base, "/v1")
	return strings.TrimRight(base, "/")
}

func agnesVideoSeconds(v any) int {
	seconds := agnesVideoDefaultSeconds
	switch n := v.(type) {
	case float64:
		seconds = int(n)
	case int:
		seconds = n
	case int64:
		seconds = int(n)
	case string:
		if parsed, err := strconv.Atoi(strings.TrimSpace(n)); err == nil {
			seconds = parsed
		}
	}
	if seconds < agnesVideoMinSeconds {
		seconds = agnesVideoMinSeconds
	}
	if seconds > agnesVideoMaxSeconds {
		seconds = agnesVideoMaxSeconds
	}
	return seconds
}

func writeAgnesVideoJSON(w http.ResponseWriter, model, taskID, videoURL string) error {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(http.StatusOK)
	out, err := json.Marshal(map[string]any{
		"id":       taskID,
		"task_id":  taskID,
		"video_id": taskID,
		"model":    model,
		"status":   "completed",
		"created":  time.Now().Unix(),
		"url":      videoURL,
		"data":     []map[string]any{{"url": videoURL}},
	})
	if err != nil {
		return err
	}
	_, _ = w.Write(out)
	return nil
}
