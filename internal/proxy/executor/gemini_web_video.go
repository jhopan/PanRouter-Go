package executor

import (
	"context"
	"encoding/base64"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strings"
	"time"

	json "encoding/json/v2"

	fhttp "github.com/bogdanfinn/fhttp"

	"panrouter/proxy/internal/providers"
)

const (
	geminiWebToolVideo = 11
	// geminiWebVideoModelID is the hex id the web app uses for its Flash
	// backing model when the media tool is selected.
	geminiWebVideoModelID = "fbb127bbb056c959"
	geminiWebDownloadOPI  = "103135050"
	geminiWebMaxVideoSize = 256 << 20
)

var (
	geminiWebVideoMaxPolls     = 45
	geminiWebVideoPollInterval = 8 * time.Second
	geminiWebVideoDownloadFn   = func(s *geminiWebSession, ctx context.Context, rawURL string) ([]byte, string, error) {
		return s.downloadVideo(ctx, rawURL)
	}
)

type GeminiWebVideoResult struct {
	B64  string
	Mime string
}

// GenerateGeminiWebVideo asks Gemini Web's Veo tool for a video. The web app
// submits an async video turn (inner[49]=11, inner[55] aspect), then the result
// is read from the conversation history (hNvQHb) and downloaded as MP4.
func GenerateGeminiWebVideo(ctx context.Context, reference *http.Client, cfg *providers.ProviderConfig, apiKey, prompt, size string) (GeminiWebVideoResult, error) {
	prompt = strings.TrimSpace(prompt)
	if prompt == "" {
		return GeminiWebVideoResult{}, fmt.Errorf("gemini-web video generation requires a prompt")
	}
	aspect := 16
	switch strings.ToLower(strings.TrimSpace(size)) {
	case "9:16", "720x1280", "1080x1920", "portrait":
		aspect = 17
	}
	session := geminiWebSessionFor(&Request{
		Ctx:    ctx,
		Client: reference,
		Config: cfg,
		APIKey: apiKey,
	})
	model := &geminiWebModel{
		ID:            geminiWebVideoModelID,
		Number:        1,
		Capacity:      1,
		CapacityField: 12,
	}
	var cid, rid string
	if err := session.streamTurnWithOptions(ctx, prompt, 0, model, nil, geminiWebTurnOptions{
		tool:        geminiWebToolVideo,
		videoAspect: aspect,
	}, func(line *geminiWebLine) error {
		if line.CID != "" {
			cid = line.CID
		}
		if line.RID != "" {
			rid = line.RID
		}
		return nil
	}); err != nil {
		return GeminiWebVideoResult{}, geminiWebClassifyFailure(err)
	}
	if cid == "" {
		return GeminiWebVideoResult{}, geminiWebFailure(http.StatusBadGateway, "gemini-web video turn produced no conversation id")
	}

	var downloadURLs []string
	for i := 0; i < geminiWebVideoMaxPolls; i++ {
		if ctx.Err() != nil {
			return GeminiWebVideoResult{}, ctx.Err()
		}
		inner, _ := json.Marshal([]any{cid, 10, nil, 1, []any{0}, []any{4}, nil, 1})
		payload, err := session.batchPayload(ctx, "hNvQHb", string(inner))
		if err == nil {
			turn := geminiWebVideoTurn(payload, rid)
			if turn != nil {
				text := geminiWebVideoTurnText(turn)
				if geminiWebVideoTurnHas(turn, "out of video generation quota") || geminiWebVideoTurnHas(turn, "as soon as your limit resets") {
					return GeminiWebVideoResult{}, geminiWebFail(http.StatusTooManyRequests, "gemini-web: this account's video generation quota is used up")
				}
				if geminiWebVideoTurnHas(turn, "can't generate that video") {
					return GeminiWebVideoResult{}, geminiWebFail(http.StatusBadRequest, "gemini-web refused the video request (content policy)")
				}
				if text != "" && !geminiWebVideoTurnHas(turn, "video_generation") && len(geminiWebVideoDownloadURLs(turn)) == 0 {
					return GeminiWebVideoResult{}, geminiWebFail(http.StatusBadRequest, "gemini-web declined to make this video: %s", truncateGeminiWebText(text, 200))
				}
				if urls := geminiWebVideoDownloadURLs(turn); len(urls) > 0 {
					downloadURLs = urls
					break
				}
			}
		}
		if i+1 < geminiWebVideoMaxPolls {
			select {
			case <-ctx.Done():
				return GeminiWebVideoResult{}, ctx.Err()
			case <-time.After(geminiWebVideoPollInterval):
			}
		}
	}
	if len(downloadURLs) == 0 {
		return GeminiWebVideoResult{}, geminiWebFail(http.StatusGatewayTimeout, "gemini-web video generation timed out")
	}

	var lastErr error
	for _, rawURL := range downloadURLs {
		if !strings.Contains(rawURL, "opi=") {
			sep := "?"
			if strings.Contains(rawURL, "?") {
				sep = "&"
			}
			rawURL += sep + "filename=artifact&opi=" + geminiWebDownloadOPI
		}
		data, mime, err := geminiWebVideoDownloadFn(session, ctx, rawURL)
		if err != nil {
			lastErr = err
			continue
		}
		if !isMP4(data) {
			if inner := mp4InProtobuf(data, 0); inner != nil {
				data = inner
			}
		}
		if len(data) == 0 {
			lastErr = fmt.Errorf("gemini-web video download was empty")
			continue
		}
		if mime == "" || strings.HasPrefix(mime, "text/html") {
			mime = "video/mp4"
		}
		return GeminiWebVideoResult{
			B64:  base64.StdEncoding.EncodeToString(data),
			Mime: mime,
		}, nil
	}
	if lastErr != nil {
		return GeminiWebVideoResult{}, lastErr
	}
	return GeminiWebVideoResult{}, geminiWebFail(http.StatusBadGateway, "gemini-web returned no downloadable video")
}

func geminiWebFail(status int, format string, args ...any) error {
	return geminiWebFailure(status, fmt.Sprintf(format, args...))
}

func truncateGeminiWebText(s string, max int) string {
	if len(s) <= max {
		return s
	}
	return s[:max]
}

func geminiWebVideoTurn(payload any, rid string) any {
	arr, ok := payload.([]any)
	if !ok {
		return nil
	}
	turns, ok := arr[0].([]any)
	if !ok {
		turns = arr
	}
	for _, turnAny := range turns {
		turn, ok := turnAny.([]any)
		if !ok || len(turn) == 0 {
			continue
		}
		if rid != "" {
			ids, _ := turn[0].([]any)
			if len(ids) < 2 || fmt.Sprint(ids[1]) != rid {
				continue
			}
		}
		return turn
	}
	if rid == "" && len(turns) > 0 {
		return turns[0]
	}
	return nil
}

func geminiWebVideoTurnText(turn any) string {
	value := turn
	for _, index := range []int{3, 0, 0, 1, 0} {
		arr, ok := value.([]any)
		if !ok || index >= len(arr) {
			return ""
		}
		value = arr[index]
	}
	text, _ := value.(string)
	return strings.TrimSpace(text)
}

func geminiWebVideoTurnHas(turn any, needle string) bool {
	var found bool
	var walk func(any)
	walk = func(value any) {
		if found {
			return
		}
		switch typed := value.(type) {
		case string:
			if strings.Contains(typed, needle) {
				found = true
			}
		case []any:
			for _, item := range typed {
				walk(item)
			}
		case map[string]any:
			for _, item := range typed {
				walk(item)
			}
		}
	}
	walk(turn)
	return found
}

func geminiWebVideoDownloadURLs(turn any) []string {
	seen := map[string]bool{}
	var urls []string
	var walk func(any)
	walk = func(value any) {
		switch typed := value.(type) {
		case string:
			if strings.Contains(typed, "contribution.usercontent.google.com/download") &&
				geminiWebIsResponseDataURL(typed) && !seen[typed] {
				seen[typed] = true
				urls = append(urls, typed)
			}
		case []any:
			for _, item := range typed {
				walk(item)
			}
		case map[string]any:
			for _, item := range typed {
				walk(item)
			}
		}
	}
	walk(turn)
	return urls
}

func geminiWebIsResponseDataURL(rawURL string) bool {
	parsed, err := url.Parse(rawURL)
	if err != nil {
		return false
	}
	encoded := parsed.Query().Get("c")
	if encoded == "" {
		return false
	}
	decoded, err := base64.RawURLEncoding.DecodeString(strings.TrimRight(encoded, "="))
	if err != nil {
		decoded, err = base64.StdEncoding.DecodeString(encoded)
		if err != nil {
			return false
		}
	}
	return strings.Contains(string(decoded), "response_data")
}

func (s *geminiWebSession) doMedia(ctx context.Context, target string) (*fhttp.Response, error) {
	request, err := fhttp.NewRequestWithContext(ctx, http.MethodGet, target, nil)
	if err != nil {
		return nil, fmt.Errorf("gemini-web: build media request: %w", err)
	}
	s.shareCredentialTo(target)
	values := map[string]string{
		"user-agent":      geminiWebUserAgent,
		"accept":          "*/*",
		"accept-language": "en-US,en;q=0.9",
		"referer":         s.endpoints.referer(),
		"sec-fetch-site":  "cross-site",
		"sec-fetch-mode":  "no-cors",
		"sec-fetch-dest":  "video",
	}
	geminiWebSetOrdered(request.Header, geminiWebNavigationOrder, values)
	request.Header[fhttp.PHeaderOrderKey] = geminiWebPseudoHeaderOrder
	return s.stealth.do(request)
}

func (s *geminiWebSession) downloadVideo(ctx context.Context, rawURL string) ([]byte, string, error) {
	target := rawURL
	for hop := 0; hop < 6; hop++ {
		resp, err := s.doMedia(ctx, target)
		if err != nil {
			return nil, "", fmt.Errorf("gemini-web: video download: %w", err)
		}
		if resp.StatusCode >= 300 && resp.StatusCode < 400 {
			location := resp.Header.Get("location")
			_ = resp.Body.Close()
			if location == "" {
				return nil, "", fmt.Errorf("gemini-web: video redirect without location")
			}
			base, err := url.Parse(target)
			if err != nil {
				return nil, "", err
			}
			next, err := base.Parse(location)
			if err != nil {
				return nil, "", err
			}
			target = next.String()
			continue
		}
		if resp.StatusCode != http.StatusOK {
			body, _ := io.ReadAll(io.LimitReader(resp.Body, 512))
			_ = resp.Body.Close()
			return nil, "", fmt.Errorf("gemini-web: video download HTTP %d: %s", resp.StatusCode, strings.TrimSpace(string(body)))
		}
		data, err := io.ReadAll(io.LimitReader(resp.Body, geminiWebMaxVideoSize+1))
		_ = resp.Body.Close()
		if err != nil {
			return nil, "", fmt.Errorf("gemini-web: read video: %w", err)
		}
		if len(data) > geminiWebMaxVideoSize {
			return nil, "", fmt.Errorf("gemini-web: generated video exceeds %d bytes", geminiWebMaxVideoSize)
		}
		mime := strings.TrimSpace(strings.Split(resp.Header.Get("content-type"), ";")[0])
		if mime == "" {
			mime = http.DetectContentType(data)
		}
		return data, mime, nil
	}
	return nil, "", fmt.Errorf("gemini-web: too many video redirects")
}

func isMP4(b []byte) bool {
	return len(b) >= 12 && string(b[4:8]) == "ftyp"
}

func mp4InProtobuf(b []byte, depth int) []byte {
	if depth > 6 {
		return nil
	}
	varint := func(i int) (uint64, int, bool) {
		var v uint64
		for shift := uint(0); i < len(b) && shift < 64; shift += 7 {
			c := b[i]
			i++
			v |= uint64(c&0x7f) << shift
			if c < 0x80 {
				return v, i, true
			}
		}
		return 0, i, false
	}
	for i := 0; i < len(b); {
		key, next, ok := varint(i)
		if !ok {
			return nil
		}
		i = next
		switch key & 7 {
		case 0:
			if _, i, ok = varint(i); !ok {
				return nil
			}
		case 1:
			i += 8
		case 5:
			i += 4
		case 2:
			n, next, ok := varint(i)
			if !ok || next+int(n) > len(b) || int(n) < 0 {
				return nil
			}
			part := b[next : next+int(n)]
			i = next + int(n)
			if isMP4(part) {
				return part
			}
			if len(part) > 1024 {
				if inner := mp4InProtobuf(part, depth+1); inner != nil {
					return inner
				}
			}
		default:
			return nil
		}
	}
	return nil
}
