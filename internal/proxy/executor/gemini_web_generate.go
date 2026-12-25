package executor

import (
	"context"
	"encoding/base64"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strings"

	fhttp "github.com/bogdanfinn/fhttp"

	"panrouter/proxy/internal/providers"
)

// GeminiWebImageResult is one generated image from Gemini Web.
type GeminiWebImageResult struct {
	B64  string
	Mime string
	URL  string
}

// GenerateGeminiWebImage asks gemini.google.com to generate an image through
// its StreamGenerate chat endpoint. Gemini Web has no separate image API:
// the prompt is sent as a normal chat turn and the response carries generated
// image URLs under candidate[12]; those URLs are downloaded with the same
// session cookies and returned as base64.
func GenerateGeminiWebImage(
	ctx context.Context,
	reference *http.Client,
	cfg *providers.ProviderConfig,
	apiKey, prompt, model, size string,
) ([]GeminiWebImageResult, error) {
	prompt = strings.TrimSpace(prompt)
	if prompt == "" {
		return nil, fmt.Errorf("gemini-web image generation requires a prompt")
	}
	session := geminiWebSessionFor(&Request{
		Ctx:    ctx,
		Client: reference,
		Config: cfg,
		APIKey: apiKey,
	})
	imagePrompt := "Generate an image"
	if strings.TrimSpace(size) != "" {
		imagePrompt += " (aspect ratio " + strings.TrimSpace(size) + ")"
	}
	imagePrompt += ": " + prompt

	var urls []string
	seen := map[string]bool{}
	if err := session.streamTurn(ctx, imagePrompt, 0, nil, nil, func(line *geminiWebLine) error {
		for _, imageURL := range line.Images {
			if seen[imageURL] {
				continue
			}
			seen[imageURL] = true
			urls = append(urls, imageURL)
		}
		return nil
	}); err != nil {
		return nil, geminiWebClassifyFailure(err)
	}
	if len(urls) == 0 {
		return nil, fmt.Errorf("gemini-web did not return a generated image")
	}

	results := make([]GeminiWebImageResult, 0, len(urls))
	var lastErr error
	for _, imageURL := range urls {
		data, mime, err := session.downloadImage(ctx, imageURL)
		if err != nil {
			lastErr = err
			continue
		}
		results = append(results, GeminiWebImageResult{
			B64:  base64.StdEncoding.EncodeToString(data),
			Mime: mime,
			URL:  imageURL,
		})
	}
	if len(results) == 0 {
		if lastErr != nil {
			return nil, lastErr
		}
		return nil, fmt.Errorf("gemini-web returned no downloadable image")
	}
	return results, nil
}

// downloadImage fetches one generated image URL, following redirects and
// preserving the session cookies across hosts. Google sometimes serves a
// full-size variant only when the URL carries a size suffix, so a failed first
// attempt retries with =s2048.
func (s *geminiWebSession) downloadImage(ctx context.Context, rawURL string) ([]byte, string, error) {
	candidates := []string{rawURL}
	if !strings.Contains(rawURL, "=s") {
		candidates = append(candidates, rawURL+"=s2048")
	}
	var lastErr error
	for _, candidate := range candidates {
		data, mime, err := s.downloadImageURL(ctx, candidate)
		if err == nil {
			return data, mime, nil
		}
		lastErr = err
	}
	return nil, "", lastErr
}

func (s *geminiWebSession) downloadImageURL(ctx context.Context, rawURL string) ([]byte, string, error) {
	target := rawURL
	for hop := 0; hop < 6; hop++ {
		resp, err := s.doImage(ctx, target)
		if err != nil {
			return nil, "", fmt.Errorf("gemini-web: image download: %w", err)
		}
		if resp.StatusCode >= 300 && resp.StatusCode < 400 {
			location := resp.Header.Get("location")
			_ = resp.Body.Close()
			if location == "" {
				return nil, "", fmt.Errorf("gemini-web: image redirect without location")
			}
			base, err := url.Parse(target)
			if err != nil {
				return nil, "", fmt.Errorf("gemini-web: parse image redirect base: %w", err)
			}
			next, err := base.Parse(location)
			if err != nil {
				return nil, "", fmt.Errorf("gemini-web: parse image redirect: %w", err)
			}
			target = next.String()
			continue
		}
		if resp.StatusCode != http.StatusOK {
			body, _ := io.ReadAll(io.LimitReader(resp.Body, 512))
			_ = resp.Body.Close()
			return nil, "", fmt.Errorf("gemini-web: image download HTTP %d: %s",
				resp.StatusCode, strings.TrimSpace(string(body)))
		}
		data, err := io.ReadAll(io.LimitReader(resp.Body, geminiWebMaxImageBytes+1))
		_ = resp.Body.Close()
		if err != nil {
			return nil, "", fmt.Errorf("gemini-web: read image: %w", err)
		}
		if len(data) > geminiWebMaxImageBytes {
			return nil, "", fmt.Errorf("gemini-web: generated image exceeds %d bytes", geminiWebMaxImageBytes)
		}
		mime := strings.TrimSpace(strings.Split(resp.Header.Get("content-type"), ";")[0])
		if mime == "" {
			mime = http.DetectContentType(data)
		}
		return data, mime, nil
	}
	return nil, "", fmt.Errorf("gemini-web: too many image redirects")
}

// doImage fetches a generated-image URL the way the Gemini page's own image
// loader does: a cross-site image request with the session cookies shared to
// the image host, rather than the same-origin XHR header set StreamGenerate
// uses.
func (s *geminiWebSession) doImage(ctx context.Context, target string) (*fhttp.Response, error) {
	request, err := fhttp.NewRequestWithContext(ctx, http.MethodGet, target, nil)
	if err != nil {
		return nil, fmt.Errorf("gemini-web: build image request: %w", err)
	}
	s.shareCredentialTo(target)
	values := map[string]string{
		"user-agent":      geminiWebUserAgent,
		"accept":          "image/avif,image/webp,image/apng,image/*,*/*;q=0.8",
		"accept-language": "en-US,en;q=0.9",
		"referer":         s.endpoints.referer(),
		"sec-fetch-site":  "cross-site",
		"sec-fetch-mode":  "no-cors",
		"sec-fetch-dest":  "image",
	}
	geminiWebSetOrdered(request.Header, geminiWebNavigationOrder, values)
	request.Header[fhttp.PHeaderOrderKey] = geminiWebPseudoHeaderOrder
	return s.stealth.do(request)
}
