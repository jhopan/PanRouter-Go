package executor

import (
	"context"
	"encoding/base64"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	json "encoding/json/v2"

	"panrouter/proxy/internal/providers"
)

func TestGenerateGeminiWebVideo(t *testing.T) {
	oldPoll := geminiWebVideoPollInterval
	oldDownload := geminiWebVideoDownloadFn
	oldPolls := geminiWebVideoMaxPolls
	geminiWebVideoPollInterval = time.Millisecond
	geminiWebVideoMaxPolls = 3
	geminiWebVideoDownloadFn = func(_ *geminiWebSession, _ context.Context, _ string) ([]byte, string, error) {
		return []byte("\x00\x00\x00\x18ftypmp42video"), "video/mp4", nil
	}
	defer func() {
		geminiWebVideoPollInterval = oldPoll
		geminiWebVideoDownloadFn = oldDownload
		geminiWebVideoMaxPolls = oldPolls
	}()

	streamPayload := []any{nil, []any{"c_video", "r_video"}, map[string]any{"7": []any{"I'm generating your video", []any{"video_generation"}}}}
	streamEncoded, _ := json.Marshal(streamPayload)
	streamLine, _ := json.Marshal([]any{[]any{"wrb.fr", nil, string(streamEncoded)}})

	historyTurn := []any{
		[]any{"c_video", "r_video"},
		[]any{"video_generation"},
		nil,
		[]any{[]any{[]any{nil, []any{"I'm generating your video"}}}},
	}
	downloadURL := "https://contribution.usercontent.google.com/download?c=" + base64.RawURLEncoding.EncodeToString([]byte("xresponse_datay"))
	historyTurn = append(historyTurn, map[string]any{"url": downloadURL})
	historyPayload := []any{[]any{historyTurn}}
	historyEncoded, _ := json.Marshal(historyPayload)
	historyLine, _ := json.Marshal([]any{[]any{"wrb.fr", nil, string(historyEncoded)}})

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch {
		case r.URL.Path == "/app":
			_, _ = w.Write([]byte(`<html><script>window.WIZ_global_data = {"cfb2h":"boq_test","FdrFJe":"123456"}</script></html>`))
		case r.URL.Path == "/_/BardChatUi/data/assistant.lamda.BardFrontendService/StreamGenerate":
			_, _ = w.Write(append(streamLine, '\n'))
		case r.URL.Path == "/_/BardChatUi/data/batchexecute":
			_, _ = w.Write(append(historyLine, '\n'))
		default:
			http.NotFound(w, r)
		}
	}))
	defer srv.Close()

	result, err := GenerateGeminiWebVideo(context.Background(), srv.Client(), &providers.ProviderConfig{BaseURL: srv.URL}, "__Secure-1PSID=cookie-video-test", "a paper boat", "1280x720")
	if err != nil {
		t.Fatalf("GenerateGeminiWebVideo: %v", err)
	}
	if result.Mime != "video/mp4" {
		t.Errorf("mime = %q, want video/mp4", result.Mime)
	}
	data, _ := base64.StdEncoding.DecodeString(result.B64)
	if !isMP4(data) {
		t.Errorf("video is not MP4: %q", data)
	}
}
