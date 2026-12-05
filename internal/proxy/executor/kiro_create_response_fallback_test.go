package executor

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"panrouter/proxy/internal/providers"
	"panrouter/proxy/internal/proxy"
)

// kiroCreateResponseFrames is one turn on the CreateResponse lane, in the event
// vocabulary that lane publishes.
const kiroCreateResponseFrames = `data: {"type":"response.output_text.delta","delta":"Hello from the lane"}
data: {"type":"response.completed","response":{"status":"completed","usage":{"input_tokens":9,"output_tokens":4}}}
data: [DONE]
`

// kiroRateLimitedUpstream answers the generate lane with the enrolled-account 429
// and the CreateResponse lane with a real turn.
func kiroRateLimitedUpstream(t *testing.T) (*httptest.Server, *int) {
	t.Helper()
	generateCalls := 0
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if strings.Contains(r.URL.Path, "/responses") {
			w.Header().Set("Content-Type", "text/event-stream")
			_, _ = w.Write([]byte(kiroCreateResponseFrames))
			return
		}
		generateCalls++
		w.WriteHeader(http.StatusTooManyRequests)
		_, _ = w.Write([]byte(`{"message":"Request rate exceeded","reason":"USER_REQUEST_RATE_EXCEEDED"}`))
	}))
	t.Cleanup(srv.Close)
	return srv, &generateCalls
}

func kiroLaneRequest(srv *httptest.Server, stream bool) *Request {
	body := `{"conversationState":{"currentMessage":{"userInputMessage":{"content":"hi","modelId":"claude-sonnet-4.5"}}},"stream":` +
		map[bool]string{true: "true", false: "false"}[stream] + `}`
	return &Request{
		Client:    srv.Client(),
		Config:    &providers.ProviderConfig{BaseURL: srv.URL, AuthHeader: "Authorization", AuthScheme: "bearer"},
		APIKey:    "bearer-token",
		Body:      []byte(body),
		IsStream:  stream,
		ModelName: "claude-sonnet-4.5",
		ConnData:  map[string]any{"region": "us-east-1"},
	}
}

// TestForwardKiro_FallsBackToCreateResponseOnRateExceeded is the case the lane
// exists for: the generate path answers 429 USER_REQUEST_RATE_EXCEEDED while the
// account's quota is intact, and the same turn answers on /v1/responses. The
// client must see the answer, not the 429.
func TestForwardKiro_FallsBackToCreateResponseOnRateExceeded(t *testing.T) {
	original := proxy.KiroCreateResponseURLTemplate
	proxy.KiroCreateResponseURLTemplate = "%s/v1/responses"
	t.Cleanup(func() { proxy.KiroCreateResponseURLTemplate = original })
	// The template is relative here, so the lane needs an absolute base: point it
	// at the same test server the generate lane uses.
	srv, generateCalls := kiroRateLimitedUpstream(t)
	proxy.KiroCreateResponseURLTemplate = srv.URL + "/%s/v1/responses"
	t.Cleanup(func() { proxy.KiroCreateResponseURLTemplate = original })

	t.Run("non-stream client gets a completion", func(t *testing.T) {
		rec := httptest.NewRecorder()
		if err := ForwardKiro(rec, kiroLaneRequest(srv, false)); err != nil {
			t.Fatalf("ForwardKiro: %v", err)
		}
		if rec.Code != http.StatusOK {
			t.Fatalf("status = %d, want 200 (the lane answered): %s", rec.Code, rec.Body.String())
		}
		var out struct {
			Object  string `json:"object"`
			Choices []struct {
				Message struct {
					Content string `json:"content"`
				} `json:"message"`
				FinishReason string `json:"finish_reason"`
			} `json:"choices"`
		}
		if err := json.Unmarshal(rec.Body.Bytes(), &out); err != nil {
			t.Fatalf("body is not JSON: %v\n%s", err, rec.Body.String())
		}
		if len(out.Choices) == 0 || out.Choices[0].Message.Content != "Hello from the lane" {
			t.Errorf("choices = %+v, want the lane's text", out.Choices)
		}
		if out.Choices[0].FinishReason != "stop" {
			t.Errorf("finish_reason = %q, want stop", out.Choices[0].FinishReason)
		}
	})

	t.Run("stream client gets the lane's chunks", func(t *testing.T) {
		rec := httptest.NewRecorder()
		if err := ForwardKiro(rec, kiroLaneRequest(srv, true)); err != nil {
			t.Fatalf("ForwardKiro: %v", err)
		}
		body := rec.Body.String()
		if !strings.Contains(body, "Hello from the lane") {
			t.Errorf("stream carried no text: %s", body)
		}
		if strings.Count(body, "[DONE]") != 1 {
			t.Errorf("want exactly one [DONE], got %d: %s", strings.Count(body, "[DONE]"), body)
		}
		if ct := rec.Header().Get("Content-Type"); ct != "text/event-stream" {
			t.Errorf("Content-Type = %q, want text/event-stream", ct)
		}
	})

	if *generateCalls == 0 {
		t.Error("the generate lane was never tried, so the fallback proves nothing")
	}
}

// TestForwardKiro_RateLimitExceededButNotEnrolledKeepsTheError guards the switch:
// a 429 that is not the enrolled-account code must reach the client unchanged,
// because a real quota answer is not helped by a second lane.
func TestForwardKiro_RateLimitExceededButNotEnrolledKeepsTheError(t *testing.T) {
	laneCalls := 0
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if strings.Contains(r.URL.Path, "/responses") {
			laneCalls++
			_, _ = w.Write([]byte(kiroCreateResponseFrames))
			return
		}
		w.WriteHeader(http.StatusTooManyRequests)
		_, _ = w.Write([]byte(`{"message":"You have reached the limit.","reason":"MONTHLY_REQUEST_COUNT"}`))
	}))
	defer srv.Close()

	original := proxy.KiroCreateResponseURLTemplate
	proxy.KiroCreateResponseURLTemplate = srv.URL + "/%s/v1/responses"
	t.Cleanup(func() { proxy.KiroCreateResponseURLTemplate = original })

	rec := httptest.NewRecorder()
	_ = ForwardKiro(rec, kiroLaneRequest(srv, false))
	if laneCalls != 0 {
		t.Errorf("the CreateResponse lane was called %d times for a monthly-quota 429", laneCalls)
	}
	if rec.Code == http.StatusOK && strings.Contains(rec.Body.String(), "Hello from the lane") {
		t.Error("a monthly-quota 429 was answered from the second lane")
	}
}
