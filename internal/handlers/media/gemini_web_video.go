package media

import (
	"fmt"
	"net/http"
	"strings"

	json "encoding/json/v2"

	"panrouter/proxy/internal/handlers/chat"
	"panrouter/proxy/internal/proxy/executor"
)

// handleGeminiWebVideo serves /v1/videos/generations for gemini-web's
// gemini-video model. Gemini Web submits Veo asynchronously through the same
// StreamGenerate conversation, then polls history for the MP4 download.
func (h *MediaHandler) handleGeminiWebVideo(w http.ResponseWriter, r *http.Request, body []byte, modelInfo *chat.ModelInfo) error {
	var req struct {
		Prompt     string `json:"prompt"`
		Model      string `json:"model"`
		Size       string `json:"size"`
		AspectRate string `json:"aspect_ratio"`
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
	size := strings.TrimSpace(req.Size)
	if size == "" {
		size = strings.TrimSpace(req.AspectRate)
	}
	result, err := executor.GenerateGeminiWebVideo(r.Context(), client, providerCfg, apiKey, req.Prompt, size)
	if err != nil {
		return err
	}
	if h.Repo != nil && conn != nil {
		_ = h.Repo.UpdateConnectionLastUsed(conn.ID)
	}
	return writeUcMediaJSON(w, result.B64, result.Mime)
}
