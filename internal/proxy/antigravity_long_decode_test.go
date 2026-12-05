package proxy_test

import (
	"bytes"
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"panrouter/proxy/internal/providers"
	"panrouter/proxy/internal/proxy"
)

// hydrogenLongDecodeBody asks for more output than one hop returns, which is what
// makes the lane answer CONTINUATION instead of a truncated turn.
func hydrogenLongDecodeBody(t *testing.T, stream bool) string {
	t.Helper()
	body, _ := json.Marshal(map[string]any{
		"model":      "gemini-4-hydrogen-high",
		"max_tokens": 200000,
		"stream":     stream,
		"messages":   []map[string]any{{"role": "user", "content": "write a long file"}},
	})
	return string(body)
}

// TestForwardGemini_JoinsLongDecodeHops is the non-streaming half: two hops must
// arrive as ONE turn, with the parts joined, the usage summed, and the
// continuation token never reaching the client.
func TestForwardGemini_JoinsLongDecodeHops(t *testing.T) {
	const firstHop = `{"response":{"candidates":[{"content":{"role":"model","parts":[{"text":"part-one"}]},"finishReason":"CONTINUATION","continuationToken":"tok-1"}],"usageMetadata":{"promptTokenCount":10,"candidatesTokenCount":5}}}`
	const secondHop = `{"response":{"candidates":[{"content":{"role":"model","parts":[{"text":"part-two"}]},"finishReason":"STOP"}],"usageMetadata":{"promptTokenCount":10,"candidatesTokenCount":7}}}`

	var calls int
	var tokenSeen string
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		raw, _ := io.ReadAll(r.Body)
		calls++
		if calls == 1 {
			_, _ = w.Write([]byte(firstHop))
			return
		}
		var envelope struct {
			Request struct {
				ContinuationToken string `json:"continuationToken"`
			} `json:"request"`
		}
		_ = json.Unmarshal(raw, &envelope)
		tokenSeen = envelope.Request.ContinuationToken
		_, _ = w.Write([]byte(secondHop))
	}))
	defer upstream.Close()

	cfg := providers.KnownProviders["antigravity"]
	cfg.BaseURL = upstream.URL

	resp, err := proxy.ForwardGemini(context.Background(), upstream.Client(), &cfg, "token-test",
		hydrogenLongDecodeBody(t, false), false, "proj-1", "gemini-4-hydrogen-high")
	if err != nil {
		t.Fatalf("ForwardGemini: %v", err)
	}
	defer resp.Body.Close()
	raw, _ := io.ReadAll(resp.Body)

	var envelope struct {
		Response struct {
			Candidates []struct {
				FinishReason      string `json:"finishReason"`
				ContinuationToken string `json:"continuationToken"`
				Content           struct {
					Role  string `json:"role"`
					Parts []struct {
						Text string `json:"text"`
					} `json:"parts"`
				} `json:"content"`
			} `json:"candidates"`
			UsageMetadata struct {
				CandidatesTokenCount int `json:"candidatesTokenCount"`
			} `json:"usageMetadata"`
			ContinuationToken string `json:"continuationToken"`
		} `json:"response"`
	}
	if err := json.Unmarshal(raw, &envelope); err != nil {
		t.Fatalf("joined body is not JSON: %v (%s)", err, raw)
	}
	if calls != 2 {
		t.Fatalf("upstream saw %d calls, want 2 (the second hop is the whole point)", calls)
	}
	if tokenSeen != "tok-1" {
		t.Errorf("hop 2 carried continuationToken %q, want tok-1", tokenSeen)
	}
	cand := envelope.Response.Candidates[0]
	var texts []string
	for _, p := range cand.Content.Parts {
		texts = append(texts, p.Text)
	}
	if strings.Join(texts, ",") != "part-one,part-two" {
		t.Errorf("joined parts = %v, want both hops in one model turn", texts)
	}
	if cand.FinishReason != "STOP" {
		t.Errorf("finishReason = %q, want the final hop's own reason", cand.FinishReason)
	}
	if cand.ContinuationToken != "" || envelope.Response.ContinuationToken != "" {
		t.Error("a continuation token reached the client")
	}
	if got := envelope.Response.UsageMetadata.CandidatesTokenCount; got != 12 {
		t.Errorf("candidatesTokenCount = %d, want 12 (5 + 7, summed across hops)", got)
	}
}

// TestForwardGemini_StreamsLongDecodeHops is the streaming half: the intermediate
// CONTINUATION is hidden so the translator keeps the turn open, and the client
// sees both hops' text with no continuation token anywhere.
func TestForwardGemini_StreamsLongDecodeHops(t *testing.T) {
	firstHop := strings.Join([]string{
		`data: {"response":{"candidates":[{"content":{"role":"model","parts":[{"text":"alpha"}]}}],"usageMetadata":{"candidatesTokenCount":5}}}`,
		"",
		`data: {"response":{"candidates":[{"content":{"role":"model","parts":[{"text":"beta"}]},"finishReason":"CONTINUATION","continuationToken":"tok-9"}],"usageMetadata":{"candidatesTokenCount":6}}}`,
		"",
	}, "\n")
	secondHop := strings.Join([]string{
		`data: {"response":{"candidates":[{"content":{"role":"model","parts":[{"text":"gamma"}]},"finishReason":"STOP"}],"usageMetadata":{"candidatesTokenCount":7}}}`,
		"",
	}, "\n")

	var calls int
	var tokenSeen string
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		raw, _ := io.ReadAll(r.Body)
		calls++
		w.Header().Set("Content-Type", "text/event-stream")
		if calls == 1 {
			_, _ = w.Write([]byte(firstHop))
			return
		}
		var envelope struct {
			Request struct {
				ContinuationToken string `json:"continuationToken"`
			} `json:"request"`
		}
		_ = json.Unmarshal(raw, &envelope)
		tokenSeen = envelope.Request.ContinuationToken
		_, _ = w.Write([]byte(secondHop))
	}))
	defer upstream.Close()

	cfg := providers.KnownProviders["antigravity"]
	cfg.BaseURL = upstream.URL

	resp, err := proxy.ForwardGemini(context.Background(), upstream.Client(), &cfg, "token-test",
		hydrogenLongDecodeBody(t, true), true, "proj-1", "gemini-4-hydrogen-high")
	if err != nil {
		t.Fatalf("ForwardGemini: %v", err)
	}
	defer resp.Body.Close()
	raw, _ := io.ReadAll(resp.Body)
	text := string(raw)

	if calls != 2 {
		t.Fatalf("upstream saw %d calls, want 2", calls)
	}
	if tokenSeen != "tok-9" {
		t.Errorf("hop 2 carried continuationToken %q, want tok-9", tokenSeen)
	}
	for _, want := range []string{"alpha", "beta", "gamma"} {
		if !strings.Contains(text, want) {
			t.Errorf("stream dropped %q: %s", want, text)
		}
	}
	if strings.Contains(text, "tok-9") || strings.Contains(text, "continuationToken") {
		t.Errorf("a continuation token reached the client: %s", text)
	}
	if strings.Contains(text, "CONTINUATION") {
		t.Errorf("the intermediate finish reason reached the client, so the turn would close early: %s", text)
	}
}

// TestForwardGemini_LongDecodeOnlyWhenAsked guards the gate: a Hydrogen turn
// under one hop, and an ordinary model over it, both keep the plain path.
func TestForwardGemini_LongDecodeOnlyWhenAsked(t *testing.T) {
	var gotMaxOutput int
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		raw, _ := io.ReadAll(r.Body)
		var envelope struct {
			Request struct {
				GenerationConfig struct {
					MaxOutputTokens int `json:"maxOutputTokens"`
				} `json:"generationConfig"`
			} `json:"request"`
		}
		_ = json.Unmarshal(raw, &envelope)
		gotMaxOutput = envelope.Request.GenerationConfig.MaxOutputTokens
		_, _ = w.Write([]byte(`{"response":{"candidates":[{"content":{"role":"model","parts":[{"text":"ok"}]},"finishReason":"STOP"}]}}`))
	}))
	defer upstream.Close()

	cfg := providers.KnownProviders["antigravity"]
	cfg.BaseURL = upstream.URL

	for _, tc := range []struct {
		name  string
		model string
		max   int
		// wantWire is the budget the envelope must carry: a long-decode family
		// keeps the large request (the hops deliver it), everything else is
		// clamped to the model's published figure.
		wantWire int
	}{
		{"hydrogen under one hop", "gemini-4-hydrogen-high", 32000, 32000},
		{"a model without the capability over one hop", "gemini-3.8-flash", 200000, 65536},
		{"hydrogen over one hop keeps the budget", "gemini-4-hydrogen-high", 200000, 200000},
	} {
		t.Run(tc.name, func(t *testing.T) {
			body, _ := json.Marshal(map[string]any{
				"model": tc.model, "max_tokens": tc.max,
				"messages": []map[string]any{{"role": "user", "content": "hi"}},
			})
			resp, err := proxy.ForwardGemini(context.Background(), upstream.Client(), &cfg, "token-test",
				string(body), false, "proj-1", tc.model)
			if err != nil {
				t.Fatalf("ForwardGemini: %v", err)
			}
			defer resp.Body.Close()
			raw, _ := io.ReadAll(resp.Body)
			if !bytes.Contains(raw, []byte(`"text":"ok"`)) {
				t.Errorf("response went through a path that rewrote it: %s", raw)
			}
			if gotMaxOutput != tc.wantWire {
				t.Errorf("envelope maxOutputTokens = %d, want %d", gotMaxOutput, tc.wantWire)
			}
		})
	}
}
