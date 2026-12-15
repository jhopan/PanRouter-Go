package executor

// Perch CLI lane — the sanctioned way to serve Perch-hosted models from a
// gateway.
//
// Perch's own HTTP surface refuses anything that is not the official client:
// /api/perch-terminal/model-call answers 403 `perch_surface_required`
// ("Perch-hosted models for use in Perch AI Web, Desktop, and CLI only. Direct
// API access is not included.") unless the request carries a turn ticket and
// the CLI's own body shape. Reproducing that gate would mean impersonating the
// CLI against its operator's terms, so this lane runs the CLI instead:
//
//	perch run --json --mode ask --model <tier> --cwd <tmp>
//
// with the conversation on stdin. The CLI owns login (`perch login`), the
// surface ticket, the Roost tier and the usage meter; the gateway only
// translates its `--json` result back to OpenAI chat completions. Credentials
// are therefore the CLI's own stored session, which is why the provider is
// noAuth.

import (
	"bytes"
	"context"
	json "encoding/json/v2"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"time"

	"panrouter/proxy/internal/log"
	"panrouter/proxy/internal/proxy"
)

const (
	// perchCLITurnTimeout bounds one `perch run`. A turn is a model call on a
	// hosted lane (measured 3–8 s for an ask-mode reply); ten minutes leaves
	// room for a slow Roost queue without pinning a child forever.
	perchCLITurnTimeout = 10 * time.Minute
	// perchCLIStdoutLimit bounds the captured JSON. `--json` carries the whole
	// event log, and an agentic run can describe many tool calls; the reply
	// text is what is read back, so the buffer is capped rather than grown.
	perchCLIStdoutLimit = 32 << 20
	// perchCLIStderrLimit bounds the diagnostic tail a failure reports.
	perchCLIStderrLimit = 8 << 10
)

// perchCLISpec is one `perch run` spawn.
type perchCLISpec struct {
	Bin   string
	Args  []string
	Stdin string
	Dir   string
}

// perchCLIExec runs one child. A package variable so the tests do not need the
// CLI installed (the lane's whole transport is a local binary).
var perchCLIExec = execPerchCLIProcess

// procErr is what a failed run reports to the client.
type procErr struct {
	err    error
	stderr string
}

// execPerchCLIProcess runs the child and returns its stdout, the bounded tail
// of its stderr, and the exit error.
//
// The prompt is handed over as a FILE on stdin, not through an os.Pipe: the CLI
// classifies fd 0 with fstat (isFile / isFIFO / isSocket) and only reads the
// "file" kind on Windows — a pipe there is read as "other" and the run aborts
// with "Prompt untuk perch run tidak ada", which is exactly what a gateway
// child inherits. A real file also keeps a long conversation out of the
// command line, which Windows caps at 32 KB.
func execPerchCLIProcess(ctx context.Context, spec perchCLISpec) ([]byte, string, error) {
	promptPath := filepath.Join(spec.Dir, "prompt.txt")
	if err := os.WriteFile(promptPath, []byte(spec.Stdin), 0o600); err != nil {
		return nil, "", fmt.Errorf("write prompt file: %w", err)
	}
	promptFile, err := os.Open(promptPath)
	if err != nil {
		return nil, "", fmt.Errorf("open prompt file: %w", err)
	}
	defer func() { _ = promptFile.Close() }()

	bin, args := perchCLIInvocation(runtime.GOOS, spec.Bin, spec.Args, os.Getenv("COMSPEC"))
	cmd := exec.CommandContext(ctx, bin, args...)
	cmd.Dir = spec.Dir
	cmd.Stdin = promptFile
	out := &limitedBuffer{max: perchCLIStdoutLimit}
	errBuf := &limitedBuffer{max: perchCLIStderrLimit}
	cmd.Stdout = out
	cmd.Stderr = errBuf
	runErr := cmd.Run()
	return out.Bytes(), strings.TrimSpace(string(errBuf.Bytes())), runErr
}

// perchCLIInvocation adapts the spawn for a batch shim. `npm i -g` installs
// perch as a `.cmd` wrapper on Windows (bin/perch is a shebang script, which
// CreateProcess cannot start), so the wrapper is run through the command
// interpreter. Split out with an explicit goos so the rule is testable on any
// host.
func perchCLIInvocation(goos, bin string, args []string, comspec string) (string, []string) {
	if goos != "windows" {
		return bin, args
	}
	switch strings.ToLower(filepath.Ext(bin)) {
	case ".cmd", ".bat":
		shell := comspec
		if shell == "" {
			shell = "cmd.exe"
		}
		return shell, append([]string{"/c", bin}, args...)
	}
	return bin, args
}

// limitedBuffer keeps the FIRST max bytes and discards the rest. Stderr keeps
// its head deliberately: the CLI's own error line comes before the noise.
type limitedBuffer struct {
	buf bytes.Buffer
	max int
}

func (b *limitedBuffer) Write(p []byte) (int, error) {
	if room := b.max - b.buf.Len(); room > 0 {
		if len(p) > room {
			b.buf.Write(p[:room])
		} else {
			b.buf.Write(p)
		}
	}
	return len(p), nil
}

func (b *limitedBuffer) Bytes() []byte { return b.buf.Bytes() }

// perchCLIBinary resolves the `perch` executable. PERCH_CLI_BIN wins (an
// operator whose gateway service has a bare PATH needs it); then the PATH
// lookup `npm i -g perchai-cli` installs into; then the bare name, whose spawn
// error names the binary.
func perchCLIBinary() string {
	if envBin := strings.TrimSpace(os.Getenv("PERCH_CLI_BIN")); envBin != "" {
		return envBin
	}
	if resolved, err := exec.LookPath("perch"); err == nil {
		return resolved
	}
	return "perch"
}

// perchCLITier maps a gateway model id onto the `--model` value `perch run`
// accepts (help: `--model standard|standard 1m|pro|pro 1m`).
func perchCLITier(model string) (string, bool) {
	switch strings.ToLower(strings.TrimSpace(model)) {
	case "", "standard", "standard-max", "standardmax":
		return "standard", true
	case "standard-1m", "standard 1m", "standard-1m-max":
		return "standard 1m", true
	case "pro":
		return "pro", true
	case "pro-1m", "pro 1m", "pro-1m-max":
		return "pro 1m", true
	}
	return "", false
}

// perchCLILimit is the wait a refusal named.
type perchCLILimit struct {
	ResetAt *string `json:"resetAt"`
}

// perchCLIResult is the `perch run --json` document this lane reads.
type perchCLIResult struct {
	OK            bool   `json:"ok"`
	Status        string `json:"status"`
	AssistantText string `json:"assistantText"`
	Error         string `json:"error"`
	ThreadID      string `json:"threadId"`
	RunID         string `json:"runId"`
	Events        []struct {
		Type          string         `json:"type"`
		ErrorCode     string         `json:"errorCode"`
		ErrorCategory string         `json:"errorCategory"`
		Limit         *perchCLILimit `json:"limit"`
	} `json:"events"`
}

// perchCLIRefusalStatus maps a failed turn onto the HTTP status the router
// knows how to act on. The CLI reports a plan gate and a full queue the same
// way a turn failure is reported (ok:false, exit 1), so the classification has
// to come from its own envelope: a plan refusal is a 403 the plan-limit path
// parks, a busy/rate-limited lane is a 429 with the wait it named, and
// everything else is an upstream 502.
func perchCLIRefusalStatus(result perchCLIResult) (int, int) {
	lower := strings.ToLower(result.Error)
	for _, event := range result.Events {
		if event.Type != "model_call_failed" {
			continue
		}
		switch event.ErrorCode {
		case "starter_model_blocked", "plan_required", "model_blocked",
			// The Pro tier on a Starter account comes back as a bare
			// `not_authorized` from the server's own ticket exchange; the same
			// code also means a session the CLI no longer holds. Both need the
			// operator to act (upgrade or `perch login`), so both are 403 —
			// a 502 would send the router round the pool for nothing.
			"not_authorized", "not_authenticated", "perch_surface_required":
			return http.StatusForbidden, 0
		case "turn_rate_limited", "usage_limit_reached", "capacity_reached":
			return http.StatusTooManyRequests, perchCLIRetryAfter(event.Limit)
		}
	}
	switch {
	case strings.Contains(lower, "starter includes"),
		strings.Contains(lower, "not authorized"),
		strings.Contains(lower, "not authenticated"):
		return http.StatusForbidden, 0
	case strings.Contains(lower, "busy right now"), strings.Contains(lower, "rate limit"),
		strings.Contains(lower, "wait a moment"):
		return http.StatusTooManyRequests, 30
	}
	return http.StatusBadGateway, 0
}

// perchCLIRetryAfter reads the wait a refusal named, defaulting to 30s (the
// CLI's own retry hint for a busy Roost lane).
func perchCLIRetryAfter(limit *perchCLILimit) int {
	if limit == nil || limit.ResetAt == nil || *limit.ResetAt == "" {
		return 30
	}
	reset, err := time.Parse(time.RFC3339, *limit.ResetAt)
	if err != nil {
		return 30
	}
	secs := int(time.Until(reset).Seconds())
	if secs < 1 {
		return 1
	}
	return secs
}

// perchCLIAbort converts a failed turn into the error the chat layer parks on.
func perchCLIAbort(result perchCLIResult) error {
	msg := strings.TrimSpace(result.Error)
	if msg == "" {
		msg = strings.TrimSpace(result.Status)
	}
	if msg == "" {
		msg = "the turn did not complete"
	}
	status, retryAfter := perchCLIRefusalStatus(result)
	body, marshalErr := json.Marshal(map[string]any{
		"error": map[string]any{
			"message": "perch-cli: " + msg,
			"type":    "upstream_error",
			"code":    status,
		},
	})
	if marshalErr != nil {
		body = []byte(`{"error":{"message":"perch-cli: the turn did not complete","type":"upstream_error","code":502}}`)
	}
	ue := &proxy.UpstreamError{StatusCode: status, Body: body}
	if retryAfter > 0 {
		ue.Header = http.Header{"Retry-After": {fmt.Sprint(retryAfter)}}
	}
	return ue
}

// ForwardPerchCLI serves one chat completion by running `perch run` locally.
func ForwardPerchCLI(w http.ResponseWriter, req *Request) error {
	ctx := req.Ctx
	if ctx == nil {
		ctx = context.Background()
	}
	if req.Config == nil {
		return errors.New("perch-cli: no provider config")
	}

	var body devinCLIRequest
	if err := json.Unmarshal(req.Body, &body); err != nil {
		return proxy.UpstreamFailure(http.StatusBadRequest, "perch-cli: invalid request body: "+err.Error())
	}
	model := req.ModelName
	if model == "" {
		model = body.Model
	}
	tier, ok := perchCLITier(model)
	if !ok {
		return proxy.UpstreamFailure(http.StatusBadRequest,
			fmt.Sprintf("perch-cli: unknown model %q; available: standard, standard-1m, pro, pro-1m", model))
	}
	prompt := devinCLIPromptText(body.Messages)
	if strings.TrimSpace(prompt) == "" {
		return proxy.UpstreamFailure(http.StatusBadRequest, "perch-cli: the request carries no messages")
	}

	// A scratch cwd keeps the turn out of the gateway's own tree: `perch run`
	// reads PERCH.md and the workspace when it is pointed at one, and the
	// gateway's directory is not the client's project.
	dir, dirErr := os.MkdirTemp("", "perch-cli-")
	if dirErr != nil {
		return fmt.Errorf("perch-cli: create working directory: %w", dirErr)
	}
	defer os.RemoveAll(dir)

	runCtx, cancel := context.WithTimeout(ctx, perchCLITurnTimeout)
	defer cancel()

	args := []string{"run", "--json", "--mode", "ask", "--model", tier, "--cwd", dir}
	log.Info("perch-cli", "running the CLI", "model", tier, "prompt_chars", len(prompt))
	stdout, stderr, err := perchCLIExec(runCtx, perchCLISpec{
		Bin:   perchCLIBinary(),
		Args:  args,
		Stdin: prompt,
		Dir:   dir,
	})
	if ctxErr := ctx.Err(); ctxErr != nil {
		return ctxErr
	}

	// The CLI answers a failed turn with its JSON document and a non-zero exit
	// (`ok:false`, `status:"failed"`). Reading the exit code first turned a
	// Starter plan refusal into "exit status 1" and threw away the reason, so
	// the document is the verdict whenever it parses.
	var result perchCLIResult
	if parseErr := json.Unmarshal(stdout, &result); parseErr == nil {
		if !result.OK || strings.TrimSpace(result.Error) != "" {
			return perchCLIAbort(result)
		}
		markTTFT(req, req.StartTime)
		return perchCLIRespond(w, req, model, result.AssistantText)
	}
	if err != nil {
		return perchCLIFailure(err, stderr)
	}
	return proxy.UpstreamFailure(http.StatusBadGateway,
		"perch-cli: the CLI did not answer with JSON; is `perch` installed and logged in?")
}

// perchCLIFailure maps a failed child to a client-facing error, naming the
// binary when it could not be started at all.
func perchCLIFailure(err error, stderr string) error {
	var exitErr *exec.ExitError
	if errors.As(err, &exitErr) {
		detail := strings.TrimSpace(stderr)
		if detail == "" {
			detail = fmt.Sprintf("exit status %d", exitErr.ExitCode())
		}
		return proxy.UpstreamFailure(http.StatusBadGateway, "perch-cli: "+detail)
	}
	// Spawn failures (ENOENT, permission) carry the resolved binary name.
	return proxy.UpstreamFailure(http.StatusBadGateway,
		"perch-cli: could not run `perch` ("+err.Error()+") — install it with `npm i -g perchai-cli` and run `perch login` on this machine")
}

// perchCLIRespond writes the CLI's text as an OpenAI chat completion, streamed
// or whole. The CLI answers once, so a stream is one content chunk, one
// finish chunk and [DONE]: the client's incremental shape without pretending
// the upstream streamed.
func perchCLIRespond(w http.ResponseWriter, req *Request, model, text string) error {
	id := fmt.Sprintf("chatcmpl-perch-%d", time.Now().UnixNano())
	created := time.Now().Unix()

	if req.IsStream {
		hw := proxy.NewHeartbeatWriter(req.Ctx, w, 0)
		defer hw.Close()
		flusher := proxy.WriteSSEHeaders(hw)
		writeChunk := func(payload map[string]any) {
			raw, err := json.Marshal(payload)
			if err != nil {
				return
			}
			frame := append([]byte("data: "), raw...)
			frame = append(frame, '\n', '\n')
			if req.ResponseBuf != nil {
				_, _ = req.ResponseBuf.Write(frame)
			}
			_, _ = hw.Write(frame)
			if flusher != nil {
				flusher.Flush()
			}
		}
		writeChunk(map[string]any{
			"id": id, "object": "chat.completion.chunk", "created": created, "model": model,
			"choices": []map[string]any{{"index": 0, "delta": map[string]any{"content": text}, "finish_reason": nil}},
		})
		writeChunk(map[string]any{
			"id": id, "object": "chat.completion.chunk", "created": created, "model": model,
			"choices": []map[string]any{{"index": 0, "delta": map[string]any{}, "finish_reason": "stop"}},
		})
		if _, err := hw.Write([]byte("data: [DONE]\n\n")); err != nil {
			return err
		}
		if flusher != nil {
			flusher.Flush()
		}
		return nil
	}

	body, err := json.Marshal(map[string]any{
		"id": id, "object": "chat.completion", "created": created, "model": model,
		"choices": []map[string]any{{
			"index":         0,
			"message":       map[string]any{"role": "assistant", "content": text},
			"finish_reason": "stop",
		}},
	})
	if err != nil {
		return fmt.Errorf("perch-cli: marshal response: %w", err)
	}
	return jsonResponse(req.Ctx, w, io.NopCloser(bytes.NewReader(body)), false, req.ResponseBuf)
}
