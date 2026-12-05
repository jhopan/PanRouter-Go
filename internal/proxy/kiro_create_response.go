// Kiro CreateResponse lane (/v1/responses) — port of
// open-sse/utils/kiroCreateResponse.js (decolua/9router 0957919c).
//
// Accounts enrolled in Kiro's create_response_api experiment get
// 429 USER_REQUEST_RATE_EXCEEDED on /generateAssistantResponse even with monthly
// quota left, because AWS throttles that path when it carries the main inference
// route. The same turn answers on POST runtime.<region>.kiro.dev/v1/responses,
// with a different body (conversationState → Responses `input`) and a different
// event vocabulary, so the lane needs its own URL, headers, body and stream
// transform. Nothing here runs unless the caller asks for it: the switch is
// KIRO_CREATE_RESPONSE=auto|always|off, default auto (fall back only on that 429).
package proxy

import (
	"bufio"
	"bytes"
	"encoding/json"
	"fmt"
	"io"
	"regexp"
	"strings"
	"time"
)

const (
	kiroCreateResponseDefaultRegion = "us-east-1"
	// kiroCreateResponseUserAgent is the IDE's ACP client, as the captured lane
	// sends it. Zone: not the Amazon-surface UA.
	kiroCreateResponseUserAgent = "KiroIDE-1.4.154-KiroIDE/acp-client"
	kiroCreateResponseAgentMode = "vibe"
)

// kiroAWSRegionRe is the shape a region must have before it may be spliced into
// the CreateResponse hostname (upstream AWS_REGION_PATTERN).
var kiroAWSRegionRe = regexp.MustCompile(`^[a-z]{2}(-gov)?-[a-z]+-\d$`)

// KiroCreateResponseURL builds the CreateResponse endpoint for one region.
//
// The region is spliced into the hostname that receives the bearer token, so
// only a region the runtime host actually serves may reach it; anything else
// keeps us-east-1. Upstream keeps the same two guards (AWS_REGION_PATTERN and
// KIRO_RUNTIME_REGIONS); this port reuses the served-region table the endpoint
// builder already trusts instead of a second copy of it.
func KiroCreateResponseURL(region string) string {
	reg := strings.TrimSpace(region)
	if !kiroAWSRegionRe.MatchString(reg) || !kiroServiceRegions["runtime"][reg] {
		reg = kiroCreateResponseDefaultRegion
	}
	return fmt.Sprintf(KiroCreateResponseURLTemplate, reg)
}

// KiroCreateResponseURLTemplate is a var, not a const, so a test can point the
// lane at an httptest server — the same seam antigravityDashboardBaseURL uses.
// It keeps a %s for the validated region.
var KiroCreateResponseURLTemplate = "https://runtime.%s.kiro.dev/v1/responses"

// KiroCreateResponseHeaders is the lane's own wire identity. It differs from the
// Amazon surfaces: the origin marker, the opt-out flag, the ACP user agent and
// the attempt hint are what this endpoint reads, and the profile/codewhisperer
// headers of the generate lane are absent.
func KiroCreateResponseHeaders(psd map[string]any, apiKey, profileArn string) map[string]string {
	headers := map[string]string{
		"Content-Type":                "application/json",
		"Authorization":               "Bearer " + apiKey,
		"x-amzn-kiro-origin":          "AI_EDITOR",
		"x-amzn-codewhisperer-optout": "true",
		"User-Agent":                  kiroCreateResponseUserAgent,
		"x-amzn-kiro-attempt":         "1;max=3",
	}
	if arn := strings.TrimSpace(profileArn); arn != "" {
		headers["x-amzn-kiro-profile"] = arn
	}
	authMethod, _ := psd["authMethod"].(string)
	switch authMethod {
	case "api_key":
		headers["TokenType"] = "API_KEY"
	case "external_idp":
		headers["TokenType"] = "EXTERNAL_IDP"
	}
	if apiKey != "" {
		headers["x-amz-sso-bearer"] = apiKey
	}
	return headers
}

// KiroCreateResponseBody converts a Kiro conversationState envelope into the
// CreateResponse payload. The conversation is the same one the generate lane
// carries: history plus the current message, tool results, images, tool
// specifications and the thinking configuration, re-expressed as Responses
// `input` items.
//
// model is the client-facing id, used only when neither the current message nor
// the envelope names an upstream one.
func KiroCreateResponseBody(kiroBody []byte, model string) ([]byte, error) {
	var envelope map[string]any
	if err := json.Unmarshal(kiroBody, &envelope); err != nil {
		return nil, fmt.Errorf("kiro create response: parse envelope: %w", err)
	}
	cs, _ := envelope["conversationState"].(map[string]any)
	current, _ := cs["currentMessage"].(map[string]any)
	history, _ := cs["history"].([]any)

	turns := make([]any, 0, len(history)+1)
	turns = append(turns, history...)
	if current != nil {
		turns = append(turns, current)
	}

	input := make([]any, 0, len(turns)*2)
	for _, rawTurn := range turns {
		turn, _ := rawTurn.(map[string]any)
		if turn == nil {
			continue
		}
		if user, ok := turn["userInputMessage"].(map[string]any); ok {
			ctx, _ := user["userInputMessageContext"].(map[string]any)
			// Tool results first: the Responses shape pairs them with the call
			// they answer, and their position in the turn does not carry meaning.
			if results, ok := ctx["toolResults"].([]any); ok {
				for _, rawResult := range results {
					result, _ := rawResult.(map[string]any)
					if result == nil {
						continue
					}
					input = append(input, map[string]any{
						"type":    "function_call_output",
						"call_id": result["toolUseId"],
						"output":  kiroContentText(result["content"]),
					})
				}
			}
			text, _ := user["content"].(string)
			var images []any
			if list, ok := user["images"].([]any); ok {
				for _, rawImage := range list {
					img, _ := rawImage.(map[string]any)
					if img == nil {
						continue
					}
					source, _ := img["source"].(map[string]any)
					bytesB64, _ := source["bytes"].(string)
					if bytesB64 == "" {
						continue
					}
					format := strings.ToLower(strings.TrimSpace(fmt.Sprint(img["format"])))
					if format == "" || format == "<nil>" {
						format = "png"
					}
					images = append(images, map[string]any{
						"type":      "input_image",
						"image_url": "data:image/" + format + ";base64," + bytesB64,
					})
				}
			}
			switch {
			case len(images) > 0:
				content := make([]any, 0, len(images)+1)
				if text != "" {
					content = append(content, map[string]any{"type": "input_text", "text": text})
				}
				content = append(content, images...)
				input = append(input, map[string]any{"role": "user", "content": content})
			case text != "":
				input = append(input, map[string]any{"role": "user", "content": text})
			}
		}
		if assistant, ok := turn["assistantResponseMessage"].(map[string]any); ok {
			if text, _ := assistant["content"].(string); text != "" {
				input = append(input, map[string]any{"role": "assistant", "content": text})
			}
			if uses, ok := assistant["toolUses"].([]any); ok {
				for _, rawUse := range uses {
					use, _ := rawUse.(map[string]any)
					if use == nil {
						continue
					}
					input = append(input, map[string]any{
						"type":      "function_call",
						"call_id":   use["toolUseId"],
						"name":      use["name"],
						"arguments": kiroArgumentsString(use["input"]),
					})
				}
			}
		}
	}

	out := map[string]any{
		"model":  kiroResolvedCreateResponseModel(envelope, current, model),
		"input":  input,
		"stream": true,
		"origin": kiroCurrentOrigin(current),
		"metadata": map[string]any{
			"kiro:agent_mode": kiroCreateResponseAgentMode,
		},
	}
	if tools := kiroCreateResponseTools(current); len(tools) > 0 {
		out["tools"] = tools
	}
	if profileArn, _ := envelope["profileArn"].(string); strings.TrimSpace(profileArn) != "" {
		out["profileArn"] = strings.TrimSpace(profileArn)
	}
	if reasoning := kiroCreateResponseReasoning(envelope); reasoning != nil {
		out["reasoning"] = reasoning
	}
	if conversationID, _ := cs["conversationId"].(string); strings.TrimSpace(conversationID) != "" {
		out["metadata"].(map[string]any)["kiro:conversation_id"] = strings.TrimSpace(conversationID)
	}
	encoded, err := json.Marshal(out)
	if err != nil {
		return nil, fmt.Errorf("kiro create response: marshal body: %w", err)
	}
	return encoded, nil
}

// kiroContentText joins the text of a tool result's content blocks, which is the
// `output` the Responses shape expects.
func kiroContentText(raw any) string {
	blocks, ok := raw.([]any)
	if !ok {
		if s, ok := raw.(string); ok {
			return s
		}
		return ""
	}
	parts := make([]string, 0, len(blocks))
	for _, rawBlock := range blocks {
		block, _ := rawBlock.(map[string]any)
		if block == nil {
			continue
		}
		if text, ok := block["text"].(string); ok {
			parts = append(parts, text)
		}
	}
	return strings.Join(parts, "\n")
}

// kiroArgumentsString renders a tool call's arguments the way the lane expects:
// the caller's own string when it is one, otherwise JSON.
func kiroArgumentsString(raw any) string {
	if s, ok := raw.(string); ok {
		return s
	}
	if raw == nil {
		return "{}"
	}
	encoded, err := json.Marshal(raw)
	if err != nil {
		return "{}"
	}
	return string(encoded)
}

func kiroResolvedCreateResponseModel(envelope, current map[string]any, model string) string {
	if current != nil {
		if user, ok := current["userInputMessage"].(map[string]any); ok {
			if id, ok := user["modelId"].(string); ok && strings.TrimSpace(id) != "" {
				return strings.TrimSpace(id)
			}
		}
	}
	if id, ok := envelope["_kiroUpstreamModel"].(string); ok && strings.TrimSpace(id) != "" {
		return strings.TrimSpace(id)
	}
	return model
}

func kiroCurrentOrigin(current map[string]any) string {
	if current != nil {
		if user, ok := current["userInputMessage"].(map[string]any); ok {
			if origin, ok := user["origin"].(string); ok && strings.TrimSpace(origin) != "" {
				return strings.TrimSpace(origin)
			}
		}
	}
	return "AI_EDITOR"
}

// kiroCreateResponseTools reads the tool declarations off the CURRENT message,
// which is where the generate lane keeps them too.
func kiroCreateResponseTools(current map[string]any) []any {
	if current == nil {
		return nil
	}
	user, _ := current["userInputMessage"].(map[string]any)
	ctx, _ := user["userInputMessageContext"].(map[string]any)
	raw, _ := ctx["tools"].([]any)
	tools := make([]any, 0, len(raw))
	for _, rawTool := range raw {
		tool, _ := rawTool.(map[string]any)
		spec, _ := tool["toolSpecification"].(map[string]any)
		name, _ := spec["name"].(string)
		if name == "" {
			continue
		}
		description, _ := spec["description"].(string)
		parameters := map[string]any{}
		if schema, ok := spec["inputSchema"].(map[string]any); ok {
			if jsonSchema, ok := schema["json"].(map[string]any); ok {
				parameters = jsonSchema
			}
		}
		tools = append(tools, map[string]any{
			"type":        "function",
			"name":        name,
			"description": description,
			"parameters":  parameters,
		})
	}
	if len(tools) == 0 {
		return nil
	}
	return tools
}

// kiroCreateResponseReasoning reads the thinking configuration the translator
// put on the envelope's additionalModelRequestFields.
func kiroCreateResponseReasoning(envelope map[string]any) map[string]any {
	fields, _ := envelope["additionalModelRequestFields"].(map[string]any)
	if fields == nil {
		return nil
	}
	str := func(v any) string {
		s, _ := v.(string)
		return strings.TrimSpace(s)
	}
	thinking, _ := fields["thinking"].(map[string]any)
	outputConfig, _ := fields["output_config"].(map[string]any)
	reasoning, _ := fields["reasoning"].(map[string]any)
	kind := str(thinking["type"])
	effort := str(outputConfig["effort"])
	if effort == "" {
		effort = str(reasoning["effort"])
	}
	summary := str(thinking["display"])
	if kind == "" && effort == "" && summary == "" {
		return nil
	}
	out := map[string]any{}
	if kind != "" {
		out["type"] = kind
	}
	if effort != "" {
		out["effort"] = effort
	}
	if summary != "" {
		out["summary"] = summary
	}
	return out
}

// KiroCreateResponseStream rewrites the lane's SSE into the OpenAI chunk stream
// every client of this gateway already understands.
//
// The lane speaks Responses events (response.output_text.delta,
// response.reasoning*.delta, function-call item events, response.completed /
// response.incomplete); the caller expects chat.completion.chunk frames ending in
// one [DONE]. The mapping is the one open-sse/utils/kiroCreateResponse.js
// performs, including its finish-reason table and its usage conversion.
func KiroCreateResponseStream(upstream io.Reader, model string) io.Reader {
	pr, pw := io.Pipe()
	go func() {
		defer pw.Close()
		id := fmt.Sprintf("chatcmpl-cr-%d", time.Now().UnixNano())
		created := time.Now().Unix()
		emittedRole := false
		toolIdx := -1
		curCallID := ""
		hasToolCalls := false
		openCalls := map[string]bool{}
		arguedCalls := map[string]bool{}

		write := func(delta map[string]any, finish any) {
			chunk := map[string]any{
				"id":      id,
				"object":  "chat.completion.chunk",
				"created": created,
				"model":   model,
				"choices": []any{map[string]any{"index": 0, "delta": delta, "finish_reason": finish}},
			}
			encoded, err := json.Marshal(chunk)
			if err != nil {
				return
			}
			_, _ = pw.Write([]byte("data: " + string(encoded) + "\n\n"))
		}
		// roleOnce carries the role on the first delta only, as the lane's own
		// transform does.
		roleDelta := func(key, text string) map[string]any {
			if emittedRole {
				return map[string]any{key: text}
			}
			emittedRole = true
			return map[string]any{"role": "assistant", key: text}
		}

		scanner := bufio.NewScanner(upstream)
		scanner.Buffer(make([]byte, 0, 64*1024), 4*1024*1024)
		for scanner.Scan() {
			line := strings.TrimSpace(scanner.Text())
			if !strings.HasPrefix(line, "data:") {
				continue
			}
			payload := strings.TrimSpace(strings.TrimPrefix(line, "data:"))
			if payload == "" || payload == "[DONE]" {
				continue
			}
			var event map[string]any
			if err := json.Unmarshal([]byte(payload), &event); err != nil {
				continue
			}
			kind, _ := event["type"].(string)
			delta, _ := event["delta"].(string)
			switch {
			case kind == "response.output_text.delta" && delta != "":
				write(roleDelta("content", delta), nil)
			case (kind == "response.reasoning_text.delta" || kind == "response.reasoning.delta") && delta != "":
				write(roleDelta("reasoning_content", delta), nil)
			case kind == "response.refusal.delta" && delta != "":
				write(roleDelta("content", delta), nil)
			case kind == "response.refusal.done":
				if refusal, ok := event["refusal"].(string); ok && refusal != "" {
					write(map[string]any{"content": refusal}, nil)
				}
			case kind == "response.output_item.added":
				item, _ := event["item"].(map[string]any)
				if item == nil {
					continue
				}
				if itemType, _ := item["type"].(string); itemType != "function_call" {
					continue
				}
				curCallID = kiroItemCallID(item)
				openCalls[curCallID] = true
				hasToolCalls = true
				toolIdx++
				emittedRole = true
				name, _ := item["name"].(string)
				write(map[string]any{"tool_calls": []any{map[string]any{
					"index": toolIdx, "id": curCallID, "type": "function",
					"function": map[string]any{"name": name, "arguments": ""},
				}}}, nil)
			case kind == "response.function_call_arguments.delta" && delta != "":
				if curCallID != "" {
					arguedCalls[curCallID] = true
				}
				write(map[string]any{"tool_calls": []any{map[string]any{
					"index": toolIdx, "function": map[string]any{"arguments": delta},
				}}}, nil)
			case kind == "response.output_item.done":
				item, _ := event["item"].(map[string]any)
				if item == nil {
					continue
				}
				if itemType, _ := item["type"].(string); itemType != "function_call" {
					continue
				}
				callID := kiroItemCallID(item)
				if !openCalls[callID] {
					continue
				}
				delete(openCalls, callID)
				// Arguments already streamed do not repeat; a call that never
				// streamed them delivers them here, once.
				if arguedCalls[callID] {
					delete(arguedCalls, callID)
					continue
				}
				if arguments, ok := item["arguments"].(string); ok && arguments != "" {
					write(map[string]any{"tool_calls": []any{map[string]any{
						"index": toolIdx, "function": map[string]any{"arguments": arguments},
					}}}, nil)
				}
			case kind == "response.completed" || kind == "response.incomplete":
				response, _ := event["response"].(map[string]any)
				finish := kiroCreateResponseFinish(kind, response, hasToolCalls)
				if usage := kiroCreateResponseUsage(response); usage != nil {
					chunk := map[string]any{
						"id": id, "object": "chat.completion.chunk", "created": created, "model": model,
						"choices": []any{map[string]any{"index": 0, "delta": map[string]any{}, "finish_reason": finish}},
						"usage":   usage,
					}
					if encoded, err := json.Marshal(chunk); err == nil {
						_, _ = pw.Write([]byte("data: " + string(encoded) + "\n\n"))
					}
				} else {
					write(map[string]any{}, finish)
				}
				_, _ = pw.Write([]byte("data: [DONE]\n\n"))
				return
			}
		}
		// The stream ended without a terminal event: close the turn honestly
		// rather than leaving a client waiting for a finish reason.
		finish := any("stop")
		if hasToolCalls {
			finish = "tool_calls"
		}
		write(map[string]any{}, finish)
		_, _ = pw.Write([]byte("data: [DONE]\n\n"))
	}()
	return pr
}

func kiroItemCallID(item map[string]any) string {
	for _, key := range []string{"call_id", "id"} {
		if v, ok := item[key].(string); ok && v != "" {
			return v
		}
	}
	return ""
}

// kiroCreateResponseFinish mirrors the lane's stop-reason table: an incomplete
// turn reports why, and everything else is tool_calls when a call was seen.
func kiroCreateResponseFinish(kind string, response map[string]any, hasToolCalls bool) string {
	incomplete := kind == "response.incomplete"
	if response != nil {
		if status, _ := response["status"].(string); status == "incomplete" {
			incomplete = true
		}
	}
	if incomplete && response != nil {
		details, _ := response["incomplete_details"].(map[string]any)
		reason, _ := details["reason"].(string)
		switch reason {
		case "max_output_tokens", "compaction_required_for_model_handoff":
			return "length"
		case "content_filter":
			return "content_filter"
		}
	}
	if hasToolCalls {
		return "tool_calls"
	}
	return "stop"
}

func kiroCreateResponseUsage(response map[string]any) map[string]any {
	if response == nil {
		return nil
	}
	usage, _ := response["usage"].(map[string]any)
	if usage == nil {
		return nil
	}
	in := kiroNum(usage["input_tokens"])
	out := kiroNum(usage["output_tokens"])
	return map[string]any{
		"prompt_tokens":     in,
		"completion_tokens": out,
		"total_tokens":      in + out,
	}
}

func kiroNum(v any) int {
	switch n := v.(type) {
	case float64:
		return int(n)
	case int:
		return n
	}
	return 0
}

// KiroCreateResponseMode reports the configured lane mode: off disables the
// fallback, always prefers the lane on every turn, auto (the default) falls back
// only on the enrolled-account 429.
func KiroCreateResponseMode(raw string) string {
	switch strings.ToLower(strings.TrimSpace(raw)) {
	case "off":
		return "off"
	case "always":
		return "always"
	}
	return "auto"
}

// KiroCreateResponseRateExceeded reports whether an upstream body is the
// enrolled-account throttling that the second lane exists for.
func KiroCreateResponseRateExceeded(body []byte) bool {
	return bytes.Contains(body, []byte("USER_REQUEST_RATE_EXCEEDED"))
}
