package chat

import (
	"bytes"
	json "encoding/json/v2"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"panrouter/proxy/internal/db"
	"panrouter/proxy/internal/translator"
)

func TestEnsureOpenAIStreamUsage(t *testing.T) {
	t.Run("adds include_usage when absent", func(t *testing.T) {
		in := []byte(`{"model":"agnes-2.5-flash","stream":true,"messages":[{"role":"user","content":"hi"}]}`)
		out := ensureOpenAIStreamUsage(in)
		var got map[string]any
		if err := json.Unmarshal(out, &got); err != nil {
			t.Fatalf("unmarshal: %v", err)
		}
		opts, _ := got["stream_options"].(map[string]any)
		if opts["include_usage"] != true {
			t.Errorf("stream_options.include_usage = %v, want true; body=%s", opts["include_usage"], out)
		}
		if got["model"] != "agnes-2.5-flash" {
			t.Errorf("model changed: %v", got["model"])
		}
	})

	t.Run("preserves explicit stream_options", func(t *testing.T) {
		in := []byte(`{"model":"m","stream":true,"stream_options":{"include_usage":false}}`)
		out := ensureOpenAIStreamUsage(in)
		if !bytes.Equal(out, in) {
			t.Errorf("explicit stream_options was rewritten: %s", out)
		}
	})

	t.Run("leaves invalid or empty body untouched", func(t *testing.T) {
		for _, in := range [][]byte{nil, []byte(""), []byte("{not-json")} {
			if out := ensureOpenAIStreamUsage(in); !bytes.Equal(out, in) {
				t.Errorf("body %q changed to %q", in, out)
			}
		}
	})
}

func TestEstimateUsageIfMissing(t *testing.T) {
	reqBody := []byte(`{"model":"agnes-2.5-flash","messages":[{"role":"user","content":"` + strings.Repeat("hello ", 40) + `"}]}`)
	metrics := &streamMetrics{}
	_, _ = metrics.ResponseBuf.Write([]byte(`data: {"choices":[{"delta":{"content":"` + strings.Repeat("world ", 60) + `"}}]}` + "\n\n"))

	usage := &translator.OpenAIUsage{}
	estimateUsageIfMissing(usage, reqBody, metrics)
	if usage.PromptTokens == 0 {
		t.Error("PromptTokens stayed 0 after estimate")
	}
	if usage.CompletionTokens == 0 {
		t.Error("CompletionTokens stayed 0 after estimate")
	}

	real := &translator.OpenAIUsage{PromptTokens: 123, CompletionTokens: 45}
	estimateUsageIfMissing(real, reqBody, metrics)
	if real.PromptTokens != 123 || real.CompletionTokens != 45 {
		t.Errorf("real usage overwritten: %+v", real)
	}
}

func TestHandleChatCompletions_StreamingAsksAndRecordsUsage(t *testing.T) {
	database, cleanup := setupChatTestDB(t)
	defer cleanup()

	var sawIncludeUsage bool
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		raw, _ := io.ReadAll(r.Body)
		var payload map[string]any
		if err := json.Unmarshal(raw, &payload); err == nil {
			if opts, ok := payload["stream_options"].(map[string]any); ok {
				sawIncludeUsage, _ = opts["include_usage"].(bool)
			}
		}
		w.Header().Set("Content-Type", "text/event-stream")
		_, _ = w.Write([]byte("data: {\"choices\":[{\"delta\":{\"content\":\"hi\"}}]}\n\n"))
		_, _ = w.Write([]byte("data: {\"choices\":[],\"usage\":{\"prompt_tokens\":12,\"completion_tokens\":3}}\n\n"))
		_, _ = w.Write([]byte("data: [DONE]\n\n"))
	}))
	defer upstream.Close()

	seedConnDB(t, database, "agnes", "conn-agnes-usage", "sk-agnes", upstream.URL)
	handler := NewChatHandler(db.NewRepo(database))
	req := httptest.NewRequest("POST", "/v1/chat/completions", strings.NewReader(`{"model":"agnes/agnes-2.5-flash","stream":true,"messages":[{"role":"user","content":"hi"}]}`))
	req.Header.Set("Content-Type", "application/json")
	rec := httptest.NewRecorder()
	handler.HandleChatCompletions(rec, req)

	if rec.Code != http.StatusOK {
		t.Fatalf("status = %d, want 200: %s", rec.Code, rec.Body.String())
	}
	if !sawIncludeUsage {
		t.Error("upstream did not receive stream_options.include_usage=true")
	}
	var promptTokens, completionTokens int
	if err := database.QueryRow(`
		SELECT promptTokens, completionTokens FROM usageHistory
		WHERE provider = 'agnes' AND connectionId = 'conn-agnes-usage'
		ORDER BY rowid DESC LIMIT 1
	`).Scan(&promptTokens, &completionTokens); err != nil {
		t.Fatalf("query usageHistory: %v", err)
	}
	if promptTokens != 12 || completionTokens != 3 {
		t.Errorf("logged usage = %d/%d, want 12/3", promptTokens, completionTokens)
	}
}
