package executor

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	json "encoding/json/v2"

	"panrouter/proxy/internal/providers"
	"panrouter/proxy/internal/proxy"
)

func perchCLITestRequest(t *testing.T, model, body string, stream bool) (*Request, *httptest.ResponseRecorder) {
	t.Helper()
	rec := httptest.NewRecorder()
	req := &Request{
		Ctx:       context.Background(),
		Config:    &providers.ProviderConfig{BaseURL: "perch://cli/run", NoAuth: true},
		Body:      []byte(body),
		ModelName: model,
		IsStream:  stream,
		StartTime: time.Now(),
	}
	return req, rec
}

func perchCLIStub(t *testing.T, stdout, stderr string, runErr error, check func(perchCLISpec)) {
	t.Helper()
	prev := perchCLIExec
	t.Cleanup(func() { perchCLIExec = prev })
	perchCLIExec = func(_ context.Context, spec perchCLISpec) ([]byte, string, error) {
		if check != nil {
			check(spec)
		}
		return []byte(stdout), stderr, runErr
	}
}

func TestPerchCLITierMapping(t *testing.T) {
	for _, tc := range []struct {
		model, want string
		ok          bool
	}{
		{"standard", "standard", true},
		{"standard-1m", "standard 1m", true},
		{"standard 1m", "standard 1m", true},
		{"pro", "pro", true},
		{"pro-1m", "pro 1m", true},
		{"gpt-5.6-luna", "", false},
	} {
		got, ok := perchCLITier(tc.model)
		if got != tc.want || ok != tc.ok {
			t.Errorf("perchCLITier(%q) = (%q, %v), want (%q, %v)", tc.model, got, ok, tc.want, tc.ok)
		}
	}
}

func TestForwardPerchCLIStreamsTheCLIText(t *testing.T) {
	perchCLIStub(t, `{"ok":true,"status":"completed","assistantText":"halo dari Perch"}`, "", nil,
		func(spec perchCLISpec) {
			args := strings.Join(spec.Args, " ")
			for _, want := range []string{"run", "--json", "--mode ask", "--model standard", "--cwd "} {
				if !strings.Contains(args, want) {
					t.Errorf("args %q missing %q", args, want)
				}
			}
			if !strings.Contains(spec.Stdin, "hi") {
				t.Errorf("prompt was not fed on stdin: %q", spec.Stdin)
			}
		})

	req, rec := perchCLITestRequest(t, "standard",
		`{"model":"standard","stream":true,"messages":[{"role":"user","content":"hi"}]}`, true)
	if err := ForwardPerchCLI(rec, req); err != nil {
		t.Fatalf("ForwardPerchCLI: %v", err)
	}
	out := rec.Body.String()
	if !strings.Contains(out, `"object":"chat.completion.chunk"`) {
		t.Errorf("no chat chunk in:\n%s", out)
	}
	if !strings.Contains(out, `"content":"halo dari Perch"`) {
		t.Errorf("CLI text missing from:\n%s", out)
	}
	if !strings.Contains(out, `"finish_reason":"stop"`) {
		t.Errorf("no finish chunk in:\n%s", out)
	}
	if !strings.HasSuffix(out, "data: [DONE]\n\n") {
		t.Errorf("stream did not end with [DONE]:\n%s", out)
	}
}

func TestForwardPerchCLINonStreamIsOneCompletion(t *testing.T) {
	perchCLIStub(t, `{"ok":true,"assistantText":"ok"}`, "", nil, nil)
	req, rec := perchCLITestRequest(t, "pro-1m",
		`{"model":"pro-1m","messages":[{"role":"user","content":"say ok"}]}`, false)
	if err := ForwardPerchCLI(rec, req); err != nil {
		t.Fatalf("ForwardPerchCLI: %v", err)
	}
	var out map[string]any
	if err := json.Unmarshal(rec.Body.Bytes(), &out); err != nil {
		t.Fatalf("response is not JSON (%v): %s", err, rec.Body.String())
	}
	choices, _ := out["choices"].([]any)
	if len(choices) != 1 {
		t.Fatalf("choices = %v, want one", out["choices"])
	}
	choice, _ := choices[0].(map[string]any)
	msg, _ := choice["message"].(map[string]any)
	if msg["content"] != "ok" {
		t.Errorf("content = %v, want ok", msg["content"])
	}
	if choice["finish_reason"] != "stop" {
		t.Errorf("finish_reason = %v, want stop", choice["finish_reason"])
	}
}

func TestForwardPerchCLIReportsTheCLIError(t *testing.T) {
	perchCLIStub(t, `{"ok":false,"error":"Not authorized"}`, "", nil, nil)
	req, rec := perchCLITestRequest(t, "standard",
		`{"messages":[{"role":"user","content":"hi"}]}`, false)
	err := ForwardPerchCLI(rec, req)
	if err == nil {
		t.Fatal("expected the CLI's refusal to surface")
	}
	if !strings.Contains(err.Error(), "Not authorized") {
		t.Errorf("error = %v, want the CLI's own message", err)
	}
}

func TestForwardPerchCLIMapsAPlanRefusalToForbidden(t *testing.T) {
	// The CLI exits 1 for a failed turn and still writes the reason; the plan
	// gate must reach the router as 403, not as a generic 502.
	perchCLIStub(t,
		`{"ok":false,"status":"failed","error":"Starter includes Roost Standard and Standard 1M only.","events":[{"type":"model_call_failed","errorCode":"starter_model_blocked"}]}`,
		"", errors.New("exit status 1"), nil)
	req, rec := perchCLITestRequest(t, "pro", `{"messages":[{"role":"user","content":"hi"}]}`, false)
	err := ForwardPerchCLI(rec, req)
	var ue *proxy.UpstreamError
	if !errors.As(err, &ue) {
		t.Fatalf("err = %T %v, want *proxy.UpstreamError", err, err)
	}
	if ue.StatusCode != http.StatusForbidden {
		t.Errorf("status = %d, want 403", ue.StatusCode)
	}
	if !strings.Contains(string(ue.Body), "Starter includes") {
		t.Errorf("body = %s", ue.Body)
	}
}

func TestForwardPerchCLIMapsABusyLaneTo429(t *testing.T) {
	reset := time.Now().Add(45 * time.Second).UTC().Format(time.RFC3339)
	perchCLIStub(t,
		`{"ok":false,"status":"failed","error":"The model is busy right now.","events":[{"type":"model_call_failed","errorCode":"turn_rate_limited","limit":{"resetAt":"`+reset+`"}}]}`,
		"", errors.New("exit status 1"), nil)
	req, rec := perchCLITestRequest(t, "standard", `{"messages":[{"role":"user","content":"hi"}]}`, false)
	err := ForwardPerchCLI(rec, req)
	var ue *proxy.UpstreamError
	if !errors.As(err, &ue) {
		t.Fatalf("err = %T %v, want *proxy.UpstreamError", err, err)
	}
	if ue.StatusCode != http.StatusTooManyRequests {
		t.Errorf("status = %d, want 429", ue.StatusCode)
	}
	if ra := ue.Header.Get("Retry-After"); ra == "" {
		t.Error("Retry-After missing on a busy lane")
	}
}

func TestForwardPerchCLIMapsNotAuthorizedToForbidden(t *testing.T) {
	// A Pro tier on Starter, and a session the CLI lost, both arrive as this:
	// the operator must upgrade or `perch login`, so the router gets 403.
	perchCLIStub(t,
		`{"ok":false,"status":"failed","error":"Not authorized","events":[{"type":"model_call_failed","errorCode":"not_authorized"}]}`,
		"", errors.New("exit status 1"), nil)
	req, rec := perchCLITestRequest(t, "pro", `{"messages":[{"role":"user","content":"hi"}]}`, false)
	err := ForwardPerchCLI(rec, req)
	var ue *proxy.UpstreamError
	if !errors.As(err, &ue) {
		t.Fatalf("err = %T %v, want *proxy.UpstreamError", err, err)
	}
	if ue.StatusCode != http.StatusForbidden {
		t.Errorf("status = %d, want 403", ue.StatusCode)
	}
}

func TestForwardPerchCLIJSONWinsOverTheExitCode(t *testing.T) {
	perchCLIStub(t, `{"ok":true,"assistantText":"tetap jalan"}`, "", errors.New("exit status 1"), nil)
	req, rec := perchCLITestRequest(t, "standard",
		`{"messages":[{"role":"user","content":"hi"}]}`, false)
	if err := ForwardPerchCLI(rec, req); err != nil {
		t.Fatalf("a parsed ok document must be served even on a non-zero exit: %v", err)
	}
	if !strings.Contains(rec.Body.String(), "tetap jalan") {
		t.Errorf("body = %s", rec.Body.String())
	}
}

func TestForwardPerchCLINamesAMissingBinary(t *testing.T) {
	perchCLIStub(t, "", "", errors.New(`exec: "perch": executable file not found in %PATH%`), nil)
	req, rec := perchCLITestRequest(t, "standard",
		`{"messages":[{"role":"user","content":"hi"}]}`, false)
	err := ForwardPerchCLI(rec, req)
	if err == nil {
		t.Fatal("expected a spawn failure")
	}
	msg := err.Error()
	for _, want := range []string{"npm i -g perchai-cli", "perch login"} {
		if !strings.Contains(msg, want) {
			t.Errorf("error %q does not tell the operator to %q", msg, want)
		}
	}
	var ue interface{ Error() string }
	if !errors.As(err, &ue) {
		t.Fatalf("error type = %T", err)
	}
	_ = http.StatusBadGateway
}

func TestPerchCLIInvocationUsesCmdForBatchShims(t *testing.T) {
	bin, args := perchCLIInvocation("windows", `C:\npm\perch.cmd`, []string{"run", "--json"}, `C:\Windows\System32\cmd.exe`)
	if bin != `C:\Windows\System32\cmd.exe` {
		t.Errorf("bin = %q, want the command interpreter", bin)
	}
	want := []string{"/c", `C:\npm\perch.cmd`, "run", "--json"}
	if len(args) != len(want) {
		t.Fatalf("args = %v, want %v", args, want)
	}
	for i := range want {
		if args[i] != want[i] {
			t.Fatalf("args = %v, want %v", args, want)
		}
	}

	// An executable and a non-Windows host are untouched.
	if bin, _ := perchCLIInvocation("windows", `C:\npm\perch.exe`, nil, ""); bin != `C:\npm\perch.exe` {
		t.Errorf("exe was wrapped: bin = %q", bin)
	}
	if bin, args := perchCLIInvocation("linux", "/usr/bin/perch", []string{"run"}, ""); bin != "/usr/bin/perch" || len(args) != 1 {
		t.Errorf("linux invocation changed: %q %v", bin, args)
	}
}

func TestForwardPerchCLIRejectsUnknownModel(t *testing.T) {
	req, rec := perchCLITestRequest(t, "gpt-5.6-luna",
		`{"messages":[{"role":"user","content":"hi"}]}`, false)
	err := ForwardPerchCLI(rec, req)
	if err == nil || !strings.Contains(err.Error(), "unknown model") {
		t.Fatalf("err = %v, want an unknown-model refusal", err)
	}
}
