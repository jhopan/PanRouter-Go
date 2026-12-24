package chat

import (
	json "panrouter/proxy/internal/fastjson"
)

// ensureOpenAIStreamUsage asks an OpenAI-compatible upstream to include its
// terminal usage chunk on a streaming response. Without stream_options
// .include_usage, most providers (Agnes included) omit usage entirely and the
// request logs IN 0 / OUT 0 even though the upstream knows the real counts.
// A client that already supplied stream_options is left untouched.
func ensureOpenAIStreamUsage(body []byte) []byte {
	if len(body) == 0 {
		return body
	}
	var payload map[string]any
	if err := json.Unmarshal(body, &payload); err != nil {
		return body
	}
	if _, ok := payload["stream_options"]; ok {
		return body
	}
	payload["stream_options"] = map[string]any{"include_usage": true}
	encoded, err := json.Marshal(payload)
	if err != nil {
		return body
	}
	return encoded
}
