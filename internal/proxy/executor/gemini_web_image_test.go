package executor

import (
	"context"
	"encoding/base64"
	"strings"
	"testing"

	json "encoding/json/v2"

	"panrouter/proxy/internal/providers"
)

func geminiWebImageStreamFixture(imageURL string) string {
	candidate := make([]any, 13)
	candidate[0] = "rc_image"
	candidate[1] = []any{"Generated image"}
	candidate[8] = []any{float64(2)}
	// Generated images live under candidate[12][7][0]; the walker also
	// tolerates the build-to-build nesting differences.
	candidate[12] = []any{[]any{
		nil, nil, nil, nil, nil, nil, nil,
		[]any{[]any{[]any{[]any{nil, nil, nil, imageURL}}}},
	}}
	payload := make([]any, 5)
	payload[1] = []any{"c_image", "r_image"}
	payload[4] = []any{candidate}
	payload = append(payload, map[string]any{"40": "cf41b0e0dd7d53e5"})
	encoded, _ := json.Marshal(payload)
	envelope, _ := json.Marshal([]any{[]any{"wrb.fr", nil, string(encoded)}})
	return ")]}'\n\n177\n" + string(envelope) + "\n" + `[["e",11,null,null,22118]]` + "\n"
}

func TestGeminiWebCandidateImageURLs(t *testing.T) {
	candidate := make([]any, 13)
	candidate[12] = []any{[]any{[]any{[]any{"https://lh3.googleusercontent.com/gg-dl/abc"}}}}
	got := geminiWebCandidateImageURLs(candidate)
	if len(got) != 1 || got[0] != "https://lh3.googleusercontent.com/gg-dl/abc" {
		t.Fatalf("image URLs = %v", got)
	}
}

func TestGenerateGeminiWebImage(t *testing.T) {
	upstream := newGeminiWebFakeUpstream(t)
	upstream.imageBody = []byte("PNGDATA")
	serverURL := withGeminiWebUpstream(t, upstream)
	upstream.streamBody = geminiWebImageStreamFixture(serverURL + "/image.png")

	results, err := GenerateGeminiWebImage(
		context.Background(),
		nil,
		&providers.ProviderConfig{BaseURL: serverURL},
		"anonymous",
		"a red apple",
		"gemini-image",
		"",
	)
	if err != nil {
		t.Fatalf("GenerateGeminiWebImage: %v", err)
	}
	if len(results) != 1 {
		t.Fatalf("results = %d, want 1", len(results))
	}
	decoded, err := base64.StdEncoding.DecodeString(results[0].B64)
	if err != nil || string(decoded) != "PNGDATA" {
		t.Fatalf("image bytes = %q (%v)", decoded, err)
	}
	if results[0].Mime != "image/png" {
		t.Errorf("mime = %q, want image/png", results[0].Mime)
	}
	if body := upstream.body(geminiWebStreamPath); !strings.Contains(body, "Generate+an+image") &&
		!strings.Contains(body, "Generate%20an%20image") {
		t.Errorf("StreamGenerate body did not carry the image prompt: %s", body)
	}
}

func TestGenerateGeminiWebImage_NoImage(t *testing.T) {
	upstream := newGeminiWebFakeUpstream(t)
	serverURL := withGeminiWebUpstream(t, upstream)
	upstream.streamBody = geminiWebStreamFixture("I cannot create images")

	if _, err := GenerateGeminiWebImage(
		context.Background(), nil, &providers.ProviderConfig{BaseURL: serverURL},
		"anonymous", "a red apple", "gemini-image", "",
	); err == nil {
		t.Fatal("expected an error when the response has no image")
	}
}
