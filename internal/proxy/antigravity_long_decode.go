package proxy

import (
	"bufio"
	"bytes"
	"context"
	json "encoding/json/v2"
	"fmt"
	"io"
	"net/http"
	"strings"

	"panrouter/proxy/internal/log"
	"panrouter/proxy/internal/translator"
)

// Gemini 4 long decode over REST.
//
// One Antigravity request ("hop") returns at most 64K output tokens. When the
// model still has budget the candidate ends with finishReason "CONTINUATION"
// plus a continuationToken, and the caller must re-send the identical request
// carrying that token until any other finish reason. Google's own SDKs run this
// loop for their callers (automatic_continuation); a REST gateway has to run it
// itself. Port of open-sse/utils/geminiLongDecode.js (decolua/9router 109e4816).
//
// The rules the reference documents, all applied here: the same request every
// hop, never append partial output to contents, send only the latest token, join
// every hop's parts into one model turn, and report usage as the sum of the hops.
const (
	antigravityFinishContinuation = "CONTINUATION"
	antigravityFinishMaxTokens    = "MAX_TOKENS"
	// antigravityLongDecodeMaxHops is 1M / 64K rounded up; the cap only guards
	// against a runaway upstream.
	antigravityLongDecodeMaxHops = 20
)

// antigravityLongDecodeHop re-sends the request with one continuation token.
type antigravityLongDecodeHop func(ctx context.Context, token string) (*http.Response, error)

// antigravityWantsLongDecode reads the output budget off the envelope that is
// about to be sent: the request only chains hops when it asks for more than one
// can return, on a family that publishes the capability.
func antigravityWantsLongDecode(sendBody []byte) (string, bool) {
	var envelope struct {
		Model   string `json:"model"`
		Request struct {
			GenerationConfig struct {
				MaxOutputTokens int `json:"maxOutputTokens"`
			} `json:"generationConfig"`
		} `json:"request"`
	}
	if err := json.Unmarshal(sendBody, &envelope); err != nil {
		return "", false
	}
	if !translator.AntigravityWantsLongDecode(envelope.Model, envelope.Request.GenerationConfig.MaxOutputTokens) {
		return "", false
	}
	return envelope.Model, true
}

// antigravityWithContinuationToken returns the same envelope carrying one
// continuation token. It is the only difference between hops: the reference
// re-sends the identical request, and so does this.
func antigravityWithContinuationToken(sendBody []byte, token string) ([]byte, error) {
	var envelope map[string]any
	if err := json.Unmarshal(sendBody, &envelope); err != nil {
		return nil, err
	}
	req, _ := envelope["request"].(map[string]any)
	if req == nil {
		return nil, fmt.Errorf("antigravity long decode: envelope has no request object")
	}
	req["continuationToken"] = token
	out, err := json.Marshal(envelope)
	if err != nil {
		return nil, err
	}
	return out, nil
}

// antigravityUnwrapHop returns the Gemini response inside the Antigravity
// envelope. The lane wraps every answer as {"response":{...}}; a bare body is
// returned as it is.
func antigravityUnwrapHop(root map[string]any) (map[string]any, bool) {
	if _, hasCandidates := root["candidates"]; !hasCandidates {
		if inner, ok := root["response"].(map[string]any); ok {
			return inner, true
		}
	}
	return root, false
}

// antigravityHopContinuation reads the hop's candidate and the token it asks the
// caller to continue with.
func antigravityHopContinuation(resp map[string]any) (map[string]any, string) {
	candidates, _ := resp["candidates"].([]any)
	if len(candidates) == 0 {
		return nil, ""
	}
	cand, _ := candidates[0].(map[string]any)
	if cand == nil {
		return nil, ""
	}
	finish, _ := cand["finishReason"].(string)
	if finish != antigravityFinishContinuation {
		return cand, ""
	}
	if token, ok := cand["continuationToken"].(string); ok && token != "" {
		return cand, token
	}
	if token, ok := resp["continuationToken"].(string); ok && token != "" {
		return cand, token
	}
	return cand, ""
}

func antigravityHopParts(cand map[string]any) []any {
	content, _ := cand["content"].(map[string]any)
	if content == nil {
		return nil
	}
	parts, _ := content["parts"].([]any)
	return parts
}

// antigravityAddUsage sums the numeric usage fields across hops, which is what
// the SDK reports; a non-numeric field keeps the latest value.
func antigravityAddUsage(total map[string]any, usage map[string]any) map[string]any {
	if len(usage) == 0 {
		return total
	}
	if total == nil {
		total = map[string]any{}
	}
	for k, v := range usage {
		f, ok := v.(float64)
		if !ok {
			total[k] = v
			continue
		}
		if prev, ok := total[k].(float64); ok {
			total[k] = prev + f
			continue
		}
		total[k] = f
	}
	return total
}

// antigravityWrapLongDecode returns the response whose body runs the remaining
// hops. A response that does not ask to continue is handed back untouched, so a
// normal turn pays nothing beyond one parse.
func antigravityWrapLongDecode(ctx context.Context, resp *http.Response, isStream bool, hop antigravityLongDecodeHop, modelName string) *http.Response {
	if isStream {
		resp.Body = &antigravityStreamChain{ctx: ctx, hop: hop, model: modelName, body: resp.Body, reader: bufio.NewReaderSize(resp.Body, 32*1024)}
		return resp
	}
	raw, err := io.ReadAll(resp.Body)
	_ = resp.Body.Close()
	if err != nil {
		resp.Body = io.NopCloser(bytes.NewReader(raw))
		return resp
	}
	merged, err := antigravityJoinHops(ctx, raw, hop, modelName)
	if err != nil {
		resp.Body = io.NopCloser(bytes.NewReader(raw))
		return resp
	}
	resp.Body = io.NopCloser(bytes.NewReader(merged))
	resp.ContentLength = int64(len(merged))
	resp.Header.Del("Content-Encoding")
	resp.Header.Set("Content-Length", fmt.Sprint(len(merged)))
	return resp
}

// antigravityJoinHops runs every remaining hop and returns one response. A
// failed later hop ends the turn as MAX_TOKENS, so the client sees a truncated
// finish rather than a half turn with no reason.
func antigravityJoinHops(ctx context.Context, first []byte, hop antigravityLongDecodeHop, modelName string) ([]byte, error) {
	var root map[string]any
	if err := json.Unmarshal(first, &root); err != nil {
		return nil, err
	}
	firstResp, wrapped := antigravityUnwrapHop(root)
	cand, token := antigravityHopContinuation(firstResp)
	parts := append([]any{}, antigravityHopParts(cand)...)
	role := "model"
	if content, ok := cand["content"].(map[string]any); ok {
		if r, ok := content["role"].(string); ok && r != "" {
			role = r
		}
	}
	usage := antigravityAddUsage(nil, mapOf(firstResp["usageMetadata"]))
	last := firstResp
	hops := 1
	for token != "" && hops < antigravityLongDecodeMaxHops {
		next, err := antigravityNextHop(ctx, hop, token, modelName)
		if err != nil {
			break
		}
		last = next
		cand, token = antigravityHopContinuation(next)
		parts = append(parts, antigravityHopParts(cand)...)
		usage = antigravityAddUsage(usage, mapOf(next["usageMetadata"]))
		hops++
	}
	if hops > 1 {
		log.Info("antigravity", "long decode joined hops", "model", modelName, "hops", hops)
	}
	final := map[string]any{}
	for k, v := range last {
		final[k] = v
	}
	lastCand := map[string]any{}
	if candidates, _ := last["candidates"].([]any); len(candidates) > 0 {
		if c, ok := candidates[0].(map[string]any); ok {
			for k, v := range c {
				lastCand[k] = v
			}
		}
	}
	lastCand["content"] = map[string]any{"role": role, "parts": parts}
	delete(lastCand, "continuationToken")
	if lastCand["finishReason"] == antigravityFinishContinuation {
		lastCand["finishReason"] = antigravityFinishMaxTokens
	}
	final["candidates"] = []any{lastCand}
	if len(usage) > 0 {
		final["usageMetadata"] = usage
	}
	delete(final, "continuationToken")
	out := final
	if wrapped {
		out = map[string]any{"response": final}
	}
	encoded, err := json.Marshal(out)
	if err != nil {
		return nil, err
	}
	return encoded, nil
}

func antigravityNextHop(ctx context.Context, hop antigravityLongDecodeHop, token, modelName string) (map[string]any, error) {
	resp, err := hop(ctx, token)
	if err != nil {
		log.Warn("antigravity", "long decode hop failed", "model", modelName, "error", err)
		return nil, err
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		preview, _ := io.ReadAll(io.LimitReader(resp.Body, 200))
		log.Warn("antigravity", "long decode hop refused", "model", modelName, "status", resp.StatusCode, "body", strings.TrimSpace(string(preview)))
		return nil, fmt.Errorf("hop status %d", resp.StatusCode)
	}
	raw, err := io.ReadAll(resp.Body)
	if err != nil {
		return nil, err
	}
	var root map[string]any
	if err := json.Unmarshal(raw, &root); err != nil {
		return nil, err
	}
	inner, _ := antigravityUnwrapHop(root)
	return inner, nil
}

func mapOf(v any) map[string]any {
	m, _ := v.(map[string]any)
	return m
}

// antigravityStreamChain forwards each hop's SSE events and starts the next hop
// when one ends on a continuation token.
//
// The intermediate CONTINUATION finish is hidden, so the translators keep the
// turn open; a checkpoint token mid-hop is dropped, because its chunks are
// already on the wire and a gateway cannot rewind to them.
type antigravityStreamChain struct {
	ctx    context.Context
	hop    antigravityLongDecodeHop
	model  string
	body   io.ReadCloser
	reader *bufio.Reader

	out       bytes.Buffer
	pending   string
	usageBase map[string]any
	hopUsage  map[string]any
	wrapped   bool
	hops      int
	done      bool
}

func (c *antigravityStreamChain) Close() error { return c.body.Close() }

func (c *antigravityStreamChain) Read(p []byte) (int, error) {
	for c.out.Len() == 0 {
		if c.done {
			return 0, io.EOF
		}
		line, err := c.reader.ReadString('\n')
		if line != "" {
			c.out.WriteString(c.transformLine(line))
		}
		if err == nil {
			continue
		}
		if err != io.EOF {
			c.done = true
			break
		}
		if !c.advanceHop() {
			c.done = true
		}
	}
	return c.out.Read(p)
}

// advanceHop starts the next hop when the finished one asked to continue.
func (c *antigravityStreamChain) advanceHop() bool {
	if c.pending == "" {
		if c.hops > 1 {
			log.Info("antigravity", "long decode streamed hops", "model", c.model, "hops", c.hops)
		}
		return false
	}
	token := c.pending
	c.pending = ""
	if c.hops >= antigravityLongDecodeMaxHops {
		c.writeTruncatedFinish()
		return false
	}
	resp, err := c.hop(c.ctx, token)
	if err != nil || resp == nil || resp.StatusCode != http.StatusOK {
		if resp != nil {
			_ = resp.Body.Close()
		}
		c.writeTruncatedFinish()
		return false
	}
	_ = c.body.Close()
	c.body = resp.Body
	c.reader = bufio.NewReaderSize(resp.Body, 32*1024)
	c.usageBase = antigravityAddUsage(c.usageBase, c.hopUsage)
	c.hopUsage = nil
	c.hops++
	return true
}

// writeTruncatedFinish ends a turn that stopped before the model finished, the
// way the reference does: MAX_TOKENS plus the usage seen so far.
func (c *antigravityStreamChain) writeTruncatedFinish() {
	resp := map[string]any{"candidates": []any{map[string]any{"finishReason": antigravityFinishMaxTokens, "index": 0}}}
	if usage := antigravityAddUsage(c.usageBase, c.hopUsage); len(usage) > 0 {
		resp["usageMetadata"] = usage
	}
	if c.wrapped {
		resp = map[string]any{"response": resp}
	}
	encoded, err := json.Marshal(resp)
	if err != nil {
		return
	}
	c.out.WriteString("data: " + string(encoded) + "\n\n")
}

// transformLine rewrites one SSE line: it hides an intermediate CONTINUATION,
// remembers the token the next hop needs, offsets the hop's cumulative usage by
// the hops before it, and never lets a continuation token reach the client.
func (c *antigravityStreamChain) transformLine(raw string) string {
	line := strings.TrimSuffix(raw, "\r")
	if !strings.HasPrefix(line, "data:") {
		return line + "\n"
	}
	payload := strings.TrimSpace(strings.TrimPrefix(line, "data:"))
	if payload == "" || payload == "[DONE]" {
		return line + "\n"
	}
	var obj map[string]any
	if err := json.Unmarshal([]byte(payload), &obj); err != nil {
		return line + "\n"
	}
	resp, wrapped := antigravityUnwrapHop(obj)
	if wrapped {
		c.wrapped = true
	}
	cand, token := antigravityHopContinuation(resp)
	if token != "" {
		c.pending = token
		delete(cand, "finishReason")
	} else if cand != nil && cand["finishReason"] == antigravityFinishContinuation {
		cand["finishReason"] = antigravityFinishMaxTokens
	}
	if cand != nil {
		delete(cand, "continuationToken")
	}
	delete(resp, "continuationToken")
	if usage := mapOf(resp["usageMetadata"]); len(usage) > 0 {
		c.hopUsage = usage
		resp["usageMetadata"] = antigravityAddUsage(c.usageBase, usage)
	}
	encoded, err := json.Marshal(obj)
	if err != nil {
		return line + "\n"
	}
	return "data: " + string(encoded) + "\n"
}
