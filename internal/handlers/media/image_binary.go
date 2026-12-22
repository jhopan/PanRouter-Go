package media

import (
	"bytes"
	"encoding/base64"
	"fmt"
	"net/http"
	"strconv"
	"strings"

	json "encoding/json/v2"
)

// bufferedImageResponse captures the JSON image response so the binary
// response_format can decode it before anything reaches the client.
type bufferedImageResponse struct {
	header http.Header
	status int
	body   bytes.Buffer
}

func newBufferedImageResponse() *bufferedImageResponse {
	return &bufferedImageResponse{header: make(http.Header)}
}

func (b *bufferedImageResponse) Header() http.Header { return b.header }

func (b *bufferedImageResponse) WriteHeader(status int) {
	if b.status == 0 {
		b.status = status
	}
}

func (b *bufferedImageResponse) Write(p []byte) (int, error) {
	if b.status == 0 {
		b.status = http.StatusOK
	}
	return b.body.Write(p)
}

func (b *bufferedImageResponse) replay(w http.ResponseWriter) {
	for k, values := range b.header {
		w.Header()[k] = append([]string(nil), values...)
	}
	status := b.status
	if status == 0 {
		status = http.StatusOK
	}
	w.Header().Set("Content-Length", strconv.Itoa(b.body.Len()))
	w.WriteHeader(status)
	_, _ = w.Write(b.body.Bytes())
}

// writeBinaryImageResponse implements ?response_format=binary for image
// generation: decode the first b64_json (or fetch its url) and return raw
// image bytes with the MIME type matching output_format. Any response that is
// not a convertible JSON image falls through unchanged.
func (h *MediaHandler) writeBinaryImageResponse(w http.ResponseWriter, r *http.Request, reqBody []byte, b *bufferedImageResponse) {
	status := b.status
	if status == 0 {
		status = http.StatusOK
	}
	if status != http.StatusOK || strings.HasPrefix(strings.ToLower(b.header.Get("Content-Type")), "image/") {
		b.replay(w)
		return
	}
	var payload struct {
		OutputFormat string `json:"output_format"`
		Data         []struct {
			B64JSON string `json:"b64_json"`
			URL     string `json:"url"`
		} `json:"data"`
	}
	if err := json.Unmarshal(b.body.Bytes(), &payload); err != nil || len(payload.Data) == 0 {
		b.replay(w)
		return
	}
	first := payload.Data[0]
	b64 := strings.TrimSpace(first.B64JSON)
	if b64 == "" && first.URL != "" && h.Client != nil {
		if decoded, err := h.resolveImageInput(r.Context(), first.URL); err == nil {
			b64 = decoded
		}
	}
	if strings.HasPrefix(b64, "data:") {
		if idx := strings.IndexByte(b64, ','); idx >= 0 {
			b64 = b64[idx+1:]
		}
	}
	if b64 == "" {
		b.replay(w)
		return
	}
	data, err := base64.StdEncoding.DecodeString(b64)
	if err != nil {
		b.replay(w)
		return
	}
	format := requestImageOutputFormat(reqBody)
	if format == "" {
		format = strings.ToLower(strings.TrimSpace(payload.OutputFormat))
	}
	mimeType, ext := imageBinaryMime(format)
	w.Header().Set("Content-Type", mimeType)
	w.Header().Set("Content-Disposition", fmt.Sprintf(`inline; filename="image.%s"`, ext))
	w.Header().Set("Access-Control-Allow-Origin", "*")
	w.Header().Set("Content-Length", strconv.Itoa(len(data)))
	w.WriteHeader(http.StatusOK)
	_, _ = w.Write(data)
}

func requestImageOutputFormat(body []byte) string {
	var req struct {
		OutputFormat string `json:"output_format"`
	}
	if err := json.Unmarshal(body, &req); err != nil {
		return ""
	}
	return strings.ToLower(strings.TrimSpace(req.OutputFormat))
}

func imageBinaryMime(format string) (mimeType, ext string) {
	switch format {
	case "jpeg", "jpg":
		return "image/jpeg", "jpg"
	case "webp":
		return "image/webp", "webp"
	default:
		return "image/png", "png"
	}
}
