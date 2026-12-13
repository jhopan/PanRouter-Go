package executor

// Zed's completion stream is JSON Lines, not Server-Sent Events.
//
// Each line is one complete JSON object — the provider's native event
// ("message_start", "content_block_delta", …) — and the lines are separated
// by a single "\n". There is no "data:" prefix and no blank-line event
// terminator, so the repository's SSE scanner reads the whole stream as one
// payload and every translation fails on it.
//
// The adapter below rewrites the JSON Lines stream into the SSE framing the
// existing bridges expect, without changing a single byte of the event
// payloads themselves. The provider-native events are then translated by the
// stock Claude and Codex bridges.

import (
	"bufio"
	"bytes"
	"encoding/json/jsontext"
	json "encoding/json/v2"
	"io"
	"strings"
)

// zedStreamEnvelope is one JSON line from cloud.zed.dev/completions: Zed wraps
// provider-native chunks under {"event": <chunk>} and stream lifecycle/errors
// under {"status": <status>}.
type zedStreamEnvelope struct {
	Event  jsontext.Value `json:"event"`
	Status jsontext.Value `json:"status"`
}

// zedJSONLToSSE rewrites a Zed Cloud JSON Lines stream into SSE frames.
//
// cloud.zed.dev/completions wraps each provider-native event in {"event": ...}
// and sends lifecycle/error frames in {"status": ...}. This adapter unwraps
// {"event": ...} verbatim (zero re-encoding of the inner payload), maps
// {"status":"stream_ended"} to [DONE] and {"status":{"failed":...}} to a
// provider error event, and skips transient status frames (queued/started/
// keep_alive). Unwrapped JSON lines and plain SSE frames pass through intact.
func zedJSONLToSSE(r io.Reader) io.Reader {
	pr, pw := io.Pipe()
	go func() {
		scanner := bufio.NewScanner(r)
		buf := make([]byte, 64*1024)
		scanner.Buffer(buf, 10*1024*1024) // tool calls and multimodal payloads run large
		for scanner.Scan() {
			// scanner.Bytes() returns a slice the scanner reuses on the next
			// Scan, so the line is copied before anything is appended to it:
			// writing into that buffer would corrupt the frame just sent.
			line := bytes.TrimSpace(bytes.Clone(scanner.Bytes()))
			if len(line) == 0 {
				continue
			}
			frame, ok := formatZedSSEFrame(line)
			if !ok {
				continue
			}
			if _, err := pw.Write(frame); err != nil {
				return
			}
		}
		_ = pw.CloseWithError(scanner.Err())
	}()
	return pr
}

// formatZedSSEFrame converts one trimmed line from Zed into an SSE frame,
// returning ok=false when the line should be skipped (transient status or
// malformed non-JSON line).
func formatZedSSEFrame(line []byte) ([]byte, bool) {
	if bytes.HasPrefix(line, []byte("event:")) {
		frame := make([]byte, 0, len(line)+2)
		frame = append(frame, line...)
		frame = append(frame, '\n', '\n')
		return frame, true
	}
	if bytes.HasPrefix(line, []byte("data:")) {
		raw := bytes.TrimSpace(line[len("data:"):])
		if len(raw) > 0 && raw[0] == '{' {
			return formatZedJSONPayload(raw)
		}
		frame := make([]byte, 0, len(line)+2)
		frame = append(frame, line...)
		frame = append(frame, '\n', '\n')
		return frame, true
	}
	if line[0] != '{' && line[0] != '[' {
		return nil, false
	}
	return formatZedJSONPayload(line)
}

func formatZedJSONPayload(raw []byte) ([]byte, bool) {
	if raw[0] == '{' {
		var env zedStreamEnvelope
		if err := json.Unmarshal(raw, &env); err == nil {
			if ev := bytes.TrimSpace(env.Event); len(ev) > 0 && !bytes.Equal(ev, []byte("null")) {
				return sseDataFrame(ev), true
			}
			if st := bytes.TrimSpace(env.Status); len(st) > 0 && !bytes.Equal(st, []byte("null")) {
				return formatZedStatusFrame(st)
			}
		}
	}
	return sseDataFrame(raw), true
}

func sseDataFrame(payload []byte) []byte {
	frame := make([]byte, 0, len(payload)+8)
	frame = append(frame, "data: "...)
	frame = append(frame, payload...)
	frame = append(frame, '\n', '\n')
	return frame
}

// formatZedStatusFrame translates Zed {"status": ...} frames: stream_ended ->
// [DONE], failed -> standard {"type":"error",...} frame so upstream error
// messages surface cleanly, and queued/started/keep_alive -> skipped.
func formatZedStatusFrame(raw []byte) ([]byte, bool) {
	var str string
	if err := json.Unmarshal(raw, &str); err == nil {
		if str == "stream_ended" {
			return sseDataFrame([]byte("[DONE]")), true
		}
		return nil, false
	}
	var obj map[string]jsontext.Value
	if err := json.Unmarshal(raw, &obj); err != nil {
		return nil, false
	}
	if _, ended := obj["stream_ended"]; ended {
		return sseDataFrame([]byte("[DONE]")), true
	}
	var typ string
	_ = json.Unmarshal(obj["type"], &typ)
	if typ == "stream_ended" {
		return sseDataFrame([]byte("[DONE]")), true
	}
	var failedRaw jsontext.Value
	if f, ok := obj["failed"]; ok {
		failedRaw = f
	} else if typ == "failed" {
		failedRaw = raw
	}
	if len(failedRaw) == 0 {
		return nil, false
	}
	msg := extractZedFailureMessage(failedRaw)
	errPayload, err := json.Marshal(map[string]any{
		"type":  "error",
		"error": map[string]any{"message": msg, "type": "upstream_error"},
	})
	if err != nil {
		return nil, false
	}
	return sseDataFrame(errPayload), true
}

func extractZedFailureMessage(raw []byte) string {
	var fields struct {
		Message string `json:"message"`
		Error   string `json:"error"`
		Code    string `json:"code"`
	}
	_ = json.Unmarshal(raw, &fields)
	for _, cand := range []string{fields.Message, fields.Error, fields.Code} {
		if s := strings.TrimSpace(cand); s != "" {
			return s
		}
	}
	return "zed completion failed"
}

// zedLooksLikeJSONL reports whether a body is a JSON Lines stream rather than
// an SSE one. A JSON Lines body starts with a JSON object; an SSE body starts
// with "data:" or "event:".
func zedLooksLikeJSONL(body []byte) bool {
	trimmed := bytes.TrimLeft(body, " \t\r\n")
	if len(trimmed) == 0 {
		return false
	}
	if bytes.HasPrefix(trimmed, []byte("data:")) || bytes.HasPrefix(trimmed, []byte("event:")) {
		return false
	}
	return trimmed[0] == '{' || trimmed[0] == '['
}

// readAllFramed re-frames a complete JSON Lines body as SSE.
func readAllFramed(body []byte) []byte {
	framed, err := io.ReadAll(zedJSONLToSSE(bytes.NewReader(body)))
	if err != nil {
		// The adapter only fails when the source reader fails, and a byte
		// slice reader does not. Returning the original body keeps the caller
		// on its own error path instead of losing the payload.
		return body
	}
	return framed
}
