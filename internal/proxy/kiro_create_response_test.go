package proxy_test

import (
	"encoding/json"
	"io"
	"strings"
	"testing"

	"panrouter/proxy/internal/proxy"
)

// TestKiroCreateResponseURL_RegionGuard pins the guard the lane exists with: the
// region is spliced into the hostname that receives the bearer token, so anything
// that is not a region the runtime host serves keeps us-east-1.
func TestKiroCreateResponseURL_RegionGuard(t *testing.T) {
	tests := []struct{ in, want string }{
		{"us-east-1", "https://runtime.us-east-1.kiro.dev/v1/responses"},
		{"eu-central-1", "https://runtime.eu-central-1.kiro.dev/v1/responses"},
		{"  eu-central-1  ", "https://runtime.eu-central-1.kiro.dev/v1/responses"},
		// Served by AWS but not by this host, so the token stays on us-east-1.
		{"us-west-2", "https://runtime.us-east-1.kiro.dev/v1/responses"},
		{"ap-southeast-2", "https://runtime.us-east-1.kiro.dev/v1/responses"},
		// A crafted value must never reach the hostname.
		{"evil.example/path", "https://runtime.us-east-1.kiro.dev/v1/responses"},
		{"us-east-1.attacker.tld", "https://runtime.us-east-1.kiro.dev/v1/responses"},
		{"", "https://runtime.us-east-1.kiro.dev/v1/responses"},
	}
	for _, tt := range tests {
		if got := proxy.KiroCreateResponseURL(tt.in); got != tt.want {
			t.Errorf("KiroCreateResponseURL(%q) = %q, want %q", tt.in, got, tt.want)
		}
	}
}

// TestKiroCreateResponseBody_ConvertsTheConversation pins the conversion the lane
// needs: the same conversation the generate lane carries, expressed as Responses
// input items, with the tools, the thinking config and the agent-mode metadata.
func TestKiroCreateResponseBody_ConvertsTheConversation(t *testing.T) {
	envelope := `{
	  "profileArn": "arn:aws:codewhisperer:eu-west-1:1:profile/A",
	  "additionalModelRequestFields": {"thinking": {"type": "enabled", "display": "summarized"}},
	  "conversationState": {
	    "conversationId": "conv-9",
	    "history": [
	      {"userInputMessage": {"content": "first question"}},
	      {"assistantResponseMessage": {"content": "first answer"}}
	    ],
	    "currentMessage": {
	      "userInputMessage": {
	        "content": "and now?",
	        "modelId": "claude-sonnet-4.5",
	        "origin": "AI_EDITOR",
	        "images": [{"format": "png", "source": {"bytes": "QUJD"}}],
	        "userInputMessageContext": {
	          "toolResults": [{"toolUseId": "call_1", "content": [{"text": "line one"}, {"text": "line two"}]}],
	          "tools": [{"toolSpecification": {"name": "read_file", "description": "Read a file", "inputSchema": {"json": {"type": "object"}}}}]
	        }
	      },
	      "assistantResponseMessage": {
	        "content": "calling the tool",
	        "toolUses": [{"toolUseId": "call_2", "name": "write_file", "input": {"path": "/x"}}]
	      }
	    }
	  }
	}`

	out, err := proxy.KiroCreateResponseBody([]byte(envelope), "claude-sonnet-4.5")
	if err != nil {
		t.Fatalf("KiroCreateResponseBody: %v", err)
	}
	var payload map[string]any
	if err := json.Unmarshal(out, &payload); err != nil {
		t.Fatalf("payload is not JSON: %v", err)
	}
	if got, _ := payload["model"].(string); got != "claude-sonnet-4.5" {
		t.Errorf("model = %q, want the current message's own", got)
	}
	if stream, _ := payload["stream"].(bool); !stream {
		t.Error("the lane is always streamed")
	}
	if arn, _ := payload["profileArn"].(string); arn != "arn:aws:codewhisperer:eu-west-1:1:profile/A" {
		t.Errorf("profileArn = %q", arn)
	}
	meta, _ := payload["metadata"].(map[string]any)
	if meta["kiro:agent_mode"] != "vibe" || meta["kiro:conversation_id"] != "conv-9" {
		t.Errorf("metadata = %v, want the agent mode and the conversation id", meta)
	}
	reasoning, _ := payload["reasoning"].(map[string]any)
	if reasoning["type"] != "enabled" || reasoning["summary"] != "summarized" {
		t.Errorf("reasoning = %v, want the thinking config", reasoning)
	}
	tools, _ := payload["tools"].([]any)
	if len(tools) != 1 {
		t.Fatalf("tools = %v, want the one declared tool", tools)
	}
	first, _ := tools[0].(map[string]any)
	if first["name"] != "read_file" || first["type"] != "function" {
		t.Errorf("tool = %v, want a function declaration", first)
	}

	input, _ := payload["input"].([]any)
	var kinds []string
	for _, raw := range input {
		item, _ := raw.(map[string]any)
		kind, _ := item["type"].(string)
		if kind == "" {
			kind, _ = item["role"].(string)
		}
		kinds = append(kinds, kind)
	}
	joined := strings.Join(kinds, ",")
	for _, want := range []string{"user,assistant", "function_call_output", "function_call"} {
		if !strings.Contains(joined, want) {
			t.Errorf("input kinds = %v, want %q present", kinds, want)
		}
	}
	// The tool result's blocks join into one output, and the call's arguments
	// render as JSON for a non-string input.
	for _, raw := range input {
		item, _ := raw.(map[string]any)
		if item["type"] == "function_call_output" {
			if out, _ := item["output"].(string); out != "line one\nline two" {
				t.Errorf("tool result output = %q, want the blocks joined by newline", out)
			}
			if id, _ := item["call_id"].(string); id != "call_1" {
				t.Errorf("tool result call_id = %q", id)
			}
		}
		if item["type"] == "function_call" {
			if args, _ := item["arguments"].(string); args != `{"path":"/x"}` {
				t.Errorf("function_call arguments = %q, want the input as JSON", args)
			}
		}
		// Only the turn that carries an image uses content blocks; a plain turn
		// stays a string, which is the shape the lane expects.
		if item["role"] == "user" {
			switch item["content"].(type) {
			case string:
				if item["content"] != "first question" {
					t.Errorf("plain user turn = %v, want the caller's text as a string", item["content"])
				}
			case []any:
				blocks := item["content"].([]any)
				if len(blocks) != 2 {
					t.Errorf("image turn blocks = %v, want the text plus the image", blocks)
				}
			default:
				t.Errorf("user content = %T, want a string or blocks", item["content"])
			}
		}
	}
}

// TestKiroCreateResponseStream_MapsTheLaneEvents feeds the lane's own event
// vocabulary and asserts the OpenAI chunks a client of this gateway expects:
// content and reasoning deltas, one tool call with its arguments, the stop
// reason, the usage and exactly one [DONE].
func TestKiroCreateResponseStream_MapsTheLaneEvents(t *testing.T) {
	frames := strings.Join([]string{
		`{"type":"response.output_text.delta","delta":"Hel"}`,
		`{"type":"response.reasoning_text.delta","delta":"thinking"}`,
		`{"type":"response.output_item.added","item":{"type":"function_call","call_id":"call_7","name":"read_file"}}`,
		`{"type":"response.function_call_arguments.delta","delta":"{\"path\""}`,
		`{"type":"response.output_item.done","item":{"type":"function_call","call_id":"call_7","arguments":"{\"path\":\"/x\"}"}}`,
		`{"type":"response.output_text.delta","delta":"lo"}`,
		`{"type":"response.completed","response":{"status":"completed","usage":{"input_tokens":12,"output_tokens":5}}}`,
	}, "\n")
	// The lane sends SSE frames; the scanner reads lines, so each frame needs its
	// own `data:` prefix.
	var sse strings.Builder
	for _, line := range strings.Split(frames, "\n") {
		sse.WriteString("data: " + line + "\n\n")
	}

	raw, err := io.ReadAll(proxy.KiroCreateResponseStream(strings.NewReader(sse.String()), "claude-sonnet-4.5"))
	if err != nil {
		t.Fatalf("read transformed stream: %v", err)
	}
	text := string(raw)

	for _, want := range []string{`"content":"Hel"`, `"reasoning_content":"thinking"`, `"name":"read_file"`, `"finish_reason":"tool_calls"`, `"total_tokens":17`} {
		if !strings.Contains(text, want) {
			t.Errorf("stream is missing %s:\n%s", want, text)
		}
	}
	if strings.Count(text, "[DONE]") != 1 {
		t.Errorf("the stream must end with exactly one [DONE], got %d:\n%s", strings.Count(text, "[DONE]"), text)
	}
	// The role travels once, on the first delta.
	if strings.Count(text, `"role":"assistant"`) != 1 {
		t.Errorf("the role must be emitted once, got %d:\n%s", strings.Count(text, `"role":"assistant"`), text)
	}
	if strings.Contains(text, `"finish_reason":null`) && strings.Count(text, `"finish_reason":"tool_calls"`) == 0 {
		t.Error("no terminal finish reason reached the client")
	}
}

// TestKiroCreateResponseMode pins the switch: anything that is not an explicit
// off or always keeps the automatic behaviour.
func TestKiroCreateResponseMode(t *testing.T) {
	for in, want := range map[string]string{
		"":        "auto",
		"auto":    "auto",
		" AUTO ":  "auto",
		"always":  "always",
		"ALWAYS":  "always",
		"off":     "off",
		"garbage": "auto",
	} {
		if got := proxy.KiroCreateResponseMode(in); got != want {
			t.Errorf("KiroCreateResponseMode(%q) = %q, want %q", in, got, want)
		}
	}
}
