package media

import (
	"fmt"
	"net/http"
	"strings"
	"time"

	json "encoding/json/v2"

	"panrouter/proxy/internal/handlers/chat"
	"panrouter/proxy/internal/proxy/executor"
)

// handleGeminiWebImage serves /v1/images/generations for gemini-web. Gemini
// Web has no separate image endpoint: the executor sends the prompt through
// the same StreamGenerate chat turn and downloads the generated image URLs.
func (h *MediaHandler) handleGeminiWebImage(w http.ResponseWriter, r *http.Request, body []byte, modelInfo *chat.ModelInfo) error {
	var req struct {
		Prompt string `json:"prompt"`
		Model  string `json:"model"`
		Size   string `json:"size"`
		N      int    `json:"n"`
	}
	_ = json.Unmarshal(body, &req)
	if strings.TrimSpace(req.Prompt) == "" {
		return fmt.Errorf("missing required field: prompt")
	}
	model := modelInfo.Model
	if model == "" {
		model = strings.TrimSpace(req.Model)
	}
	conn, connData, err := h.ChatH.GetBestConnectionWithContext(r.Context(), "gemini-web", modelInfo.ConnectionID, nil, model)
	if err != nil || connData == nil {
		return fmt.Errorf("no active connection for gemini-web: %w", err)
	}
	providerCfg, err := h.ChatH.GetProviderConfig("gemini-web", connData)
	if err != nil {
		return fmt.Errorf("get gemini-web config: %w", err)
	}
	client, err := h.ChatH.GetClientForConnection(connData)
	if err != nil {
		return err
	}
	apiKey := chat.ExtractAPIKey(connData)
	results, err := executor.GenerateGeminiWebImage(r.Context(), client, providerCfg, apiKey, req.Prompt, model, req.Size)
	if err != nil {
		return err
	}
	n := req.N
	if n > 0 && len(results) > n {
		results = results[:n]
	}
	data := make([]map[string]any, 0, len(results))
	for _, image := range results {
		entry := map[string]any{"b64_json": image.B64}
		if image.Mime != "" {
			entry["mime_type"] = image.Mime
		}
		data = append(data, entry)
	}
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(http.StatusOK)
	out, _ := json.Marshal(map[string]any{
		"created": time.Now().Unix(),
		"data":    data,
	})
	_, _ = w.Write(out)
	if h.Repo != nil && conn != nil {
		_ = h.Repo.UpdateConnectionLastUsed(conn.ID)
	}
	return nil
}
