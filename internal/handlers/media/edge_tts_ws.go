package media

import (
	"bytes"
	"context"
	"crypto/rand"
	"encoding/binary"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/url"
	"regexp"
	"strings"
	"syscall"
	"time"
	"unicode/utf8"

	"github.com/gorilla/websocket"
)

// Edge Read Aloud WebSocket protocol — port of rany2/edge-tts.
// The Bing Translator /tfettts endpoint has a ~200 character limit; the
// official Edge endpoint streams SSML over WebSocket and supports long text.
var edgeTTSWSSURL = "wss://speech.platform.bing.com/consumer/speech/synthesize/readaloud/edge/v1"

var edgeVoicePattern = regexp.MustCompile(`^([a-z]{2,}(-[A-Z][a-z]{3})?)-([A-Z]{2,})-(.+Neural)$`)

const edgeSpeechConfig = `{"context":{"synthesis":{"audio":{"metadataoptions":{"sentenceBoundaryEnabled":"false","wordBoundaryEnabled":"true"},"outputFormat":"audio-24khz-48kbitrate-mono-mp3"}}}}`

const edgeTTSCallAttempts = 3

var edgeTTSRetryDelay = 500 * time.Millisecond

func synthesizeEdgeTTSWebSocket(ctx context.Context, client *http.Client, text, voice string) ([]byte, error) {
	if strings.TrimSpace(text) == "" {
		return nil, fmt.Errorf("empty text for TTS")
	}
	if voice == "" || voice == "default" || voice == "alloy" {
		voice = "en-US-AriaNeural"
	}
	fullVoice := edgeVoiceName(voice)
	chunks := edgeSplitText(text)
	if len(chunks) == 0 {
		return nil, fmt.Errorf("empty text for TTS")
	}
	var audio bytes.Buffer
	for i, chunk := range chunks {
		part, err := synthesizeEdgeChunk(ctx, client, chunk, fullVoice)
		if err != nil {
			return nil, fmt.Errorf("edge tts chunk %d/%d: %w", i+1, len(chunks), err)
		}
		audio.Write(part)
	}
	return audio.Bytes(), nil
}

func edgeVoiceName(voice string) string {
	voice = strings.TrimSpace(voice)
	if strings.HasPrefix(voice, "Microsoft Server Speech Text to Speech Voice (") {
		return voice
	}
	m := edgeVoicePattern.FindStringSubmatch(voice)
	if len(m) != 5 {
		return voice
	}
	lang, region, name := m[1], m[3], m[4]
	if idx := strings.IndexByte(name, '-'); idx >= 0 {
		region = region + "-" + name[:idx]
		name = name[idx+1:]
	}
	return fmt.Sprintf("Microsoft Server Speech Text to Speech Voice (%s-%s, %s)", lang, region, name)
}

func synthesizeEdgeChunk(ctx context.Context, client *http.Client, chunk, voice string) ([]byte, error) {
	var skew time.Duration
	var lastErr error
	for attempt := 0; attempt < edgeTTSCallAttempts; attempt++ {
		if attempt > 0 {
			if err := sleepEdgeTTSRetry(ctx, edgeTTSRetryDelay<<(attempt-1)); err != nil {
				return nil, err
			}
		}
		conn, resp, err := edgeDial(ctx, client, time.Now().Add(skew))
		if err != nil {
			status := 0
			if resp != nil {
				status = resp.StatusCode
				if resp.Body != nil {
					_ = resp.Body.Close()
				}
			}
			if status == http.StatusForbidden && attempt == 0 {
				if serverDate, parseErr := http.ParseTime(resp.Header.Get("Date")); parseErr == nil {
					skew = serverDate.Sub(time.Now())
					continue
				}
			}
			lastErr = fmt.Errorf("edge tts websocket handshake failed: %w", err)
			if !edgeTTSRetryableHandshake(status, err) {
				return nil, lastErr
			}
			continue
		}
		audio, err := edgeConverse(ctx, conn, chunk, voice)
		_ = conn.Close()
		if err == nil {
			return audio, nil
		}
		lastErr = err
		// Once audio has arrived, replaying the whole turn would duplicate the
		// beginning of the sentence; return the partial bytes and let the caller
		// surface the failure instead.
		if len(audio) > 0 || !edgeTTSRetryableError(err) {
			return audio, err
		}
	}
	if lastErr != nil {
		return nil, lastErr
	}
	return nil, fmt.Errorf("edge tts handshake failed")
}

func edgeTTSRetryableHandshake(status int, err error) bool {
	if errors.Is(err, context.Canceled) || errors.Is(err, context.DeadlineExceeded) {
		return false
	}
	if status != 0 {
		return status == http.StatusTooManyRequests || status >= 500
	}
	return edgeTTSRetryableError(err)
}

func edgeTTSRetryableError(err error) bool {
	if err == nil {
		return false
	}
	if errors.Is(err, context.Canceled) || errors.Is(err, context.DeadlineExceeded) {
		return false
	}
	if errors.Is(err, io.EOF) || errors.Is(err, io.ErrUnexpectedEOF) || errors.Is(err, net.ErrClosed) {
		return true
	}
	if errors.Is(err, syscall.ECONNRESET) || errors.Is(err, syscall.ECONNREFUSED) ||
		errors.Is(err, syscall.EPIPE) || errors.Is(err, syscall.ETIMEDOUT) {
		return true
	}
	var netErr net.Error
	if errors.As(err, &netErr) && (netErr.Timeout() || netErr.Temporary()) {
		return true
	}
	var closeErr *websocket.CloseError
	if errors.As(err, &closeErr) {
		switch closeErr.Code {
		case websocket.CloseAbnormalClosure, websocket.CloseGoingAway,
			websocket.CloseInternalServerErr, websocket.CloseServiceRestart,
			websocket.CloseTryAgainLater:
			return true
		}
	}
	msg := strings.ToLower(err.Error())
	return strings.Contains(msg, "connection reset") ||
		strings.Contains(msg, "connection was aborted") ||
		strings.Contains(msg, "broken pipe") ||
		strings.Contains(msg, "unexpected eof") ||
		strings.Contains(msg, "closed before audio") ||
		strings.Contains(msg, "closed before turn.end") ||
		strings.Contains(msg, "connection refused") ||
		strings.Contains(msg, "wsasend") ||
		strings.Contains(msg, "wsarecv") ||
		strings.Contains(msg, "i/o timeout")
}

func sleepEdgeTTSRetry(ctx context.Context, delay time.Duration) error {
	if delay <= 0 {
		return nil
	}
	timer := time.NewTimer(delay)
	defer timer.Stop()
	select {
	case <-ctx.Done():
		return ctx.Err()
	case <-timer.C:
		return nil
	}
}

func edgeDial(ctx context.Context, client *http.Client, now time.Time) (*websocket.Conn, *http.Response, error) {
	connectionID, err := edgeRandomHex(16)
	if err != nil {
		return nil, nil, err
	}
	muid, err := edgeRandomHex(16)
	if err != nil {
		return nil, nil, err
	}
	u, err := url.Parse(edgeTTSWSSURL)
	if err != nil {
		return nil, nil, fmt.Errorf("parse edge tts url: %w", err)
	}
	q := u.Query()
	q.Set("TrustedClientToken", edgeTrustedClientToken)
	q.Set("ConnectionId", connectionID)
	q.Set("Sec-MS-GEC", edgeSecMSGEC(now))
	q.Set("Sec-MS-GEC-Version", edgeSecMSGECVersion)
	u.RawQuery = q.Encode()

	headers := http.Header{}
	headers.Set("Pragma", "no-cache")
	headers.Set("Cache-Control", "no-cache")
	headers.Set("Origin", "chrome-extension://jdiccldimpdaibmpdkjnbmckianbfold")
	headers.Set("Accept-Encoding", "gzip, deflate, br, zstd")
	headers.Set("Accept-Language", "en-US,en;q=0.9")
	headers.Set("User-Agent", fmt.Sprintf(
		"Mozilla/5.0 (Windows NT 10.0; Win64; x64) AppleWebKit/537.36 (KHTML, like Gecko) Chrome/%s.0.0.0 Safari/537.36 Edg/%s.0.0.0",
		edgeChromiumMajor, edgeChromiumMajor,
	))
	headers.Set("Cookie", "muid="+strings.ToUpper(muid)+";")

	dialer := *websocket.DefaultDialer
	dialer.HandshakeTimeout = 15 * time.Second
	dialer.EnableCompression = true
	dialer.Proxy = nil
	if client != nil {
		if tr, ok := client.Transport.(*http.Transport); ok {
			if tr.Proxy != nil {
				dialer.Proxy = tr.Proxy
			}
			if tr.DialContext != nil {
				dialer.NetDialContext = tr.DialContext
			}
			dialer.TLSClientConfig = tr.TLSClientConfig
		}
	}
	// Direct connections try IPv4 first: Edge's IPv6 path intermittently
	// resets before the first audio frame, while IPv4 stays stable. Proxy
	// connections keep their configured dialer.
	if dialer.Proxy == nil && dialer.NetDialContext == nil {
		dialer.NetDialContext = edgeDialContext
	}
	return dialer.DialContext(ctx, u.String(), headers)
}

func edgeDialContext(ctx context.Context, network, addr string) (net.Conn, error) {
	host, port, err := net.SplitHostPort(addr)
	if err != nil {
		return (&net.Dialer{Timeout: 15 * time.Second}).DialContext(ctx, network, addr)
	}
	ips, err := net.DefaultResolver.LookupIPAddr(ctx, host)
	if err != nil || len(ips) == 0 {
		return (&net.Dialer{Timeout: 15 * time.Second}).DialContext(ctx, network, addr)
	}
	var lastErr error
	for _, ip := range edgePreferIPv4(ips) {
		conn, err := (&net.Dialer{Timeout: 10 * time.Second}).DialContext(ctx, "tcp", net.JoinHostPort(ip.IP.String(), port))
		if err == nil {
			return conn, nil
		}
		lastErr = err
	}
	if lastErr == nil {
		lastErr = fmt.Errorf("no addresses resolved for %s", host)
	}
	return nil, lastErr
}

func edgePreferIPv4(ips []net.IPAddr) []net.IPAddr {
	out := make([]net.IPAddr, 0, len(ips))
	for _, ip := range ips {
		if ip.IP.To4() != nil {
			out = append(out, ip)
		}
	}
	for _, ip := range ips {
		if ip.IP.To4() == nil {
			out = append(out, ip)
		}
	}
	return out
}

func edgeConverse(ctx context.Context, conn *websocket.Conn, chunk, voice string) ([]byte, error) {
	timestamp := edgeTimestamp(time.Now())
	config := fmt.Sprintf("X-Timestamp:%s\r\nContent-Type:application/json; charset=utf-8\r\nPath:speech.config\r\n\r\n%s\r\n", timestamp, edgeSpeechConfig)
	if err := conn.WriteMessage(websocket.TextMessage, []byte(config)); err != nil {
		return nil, fmt.Errorf("send edge speech.config: %w", err)
	}
	requestID, err := edgeRandomHex(16)
	if err != nil {
		return nil, err
	}
	ssml := fmt.Sprintf(
		"<speak version='1.0' xmlns='http://www.w3.org/2001/10/synthesis' xml:lang='en-US'><voice name='%s'><prosody pitch='+0Hz' rate='+0%%' volume='+0%%'>%s</prosody></voice></speak>",
		voice, chunk,
	)
	ssmlMessage := fmt.Sprintf("X-RequestId:%s\r\nContent-Type:application/ssml+xml\r\nX-Timestamp:%sZ\r\nPath:ssml\r\n\r\n%s", requestID, timestamp, ssml)
	if err := conn.WriteMessage(websocket.TextMessage, []byte(ssmlMessage)); err != nil {
		return nil, fmt.Errorf("send edge ssml: %w", err)
	}

	var audio bytes.Buffer
	for {
		select {
		case <-ctx.Done():
			return audio.Bytes(), ctx.Err()
		default:
		}
		_ = conn.SetReadDeadline(time.Now().Add(60 * time.Second))
		msgType, data, err := conn.ReadMessage()
		if err != nil {
			if audio.Len() > 0 {
				return audio.Bytes(), fmt.Errorf("edge tts closed before turn.end: %w", err)
			}
			return nil, fmt.Errorf("edge tts closed before audio: %w", err)
		}
		switch msgType {
		case websocket.BinaryMessage:
			headers, payload, err := edgeParseBinaryMessage(data)
			if err != nil {
				return nil, err
			}
			if headers["Path"] != "audio" {
				continue
			}
			contentType := headers["Content-Type"]
			if contentType != "" && contentType != "audio/mpeg" {
				return nil, fmt.Errorf("edge tts unexpected content-type %q", contentType)
			}
			if len(payload) == 0 {
				continue
			}
			if contentType == "" {
				return nil, fmt.Errorf("edge tts audio frame missing content-type")
			}
			audio.Write(payload)
		case websocket.TextMessage:
			headers, _ := edgeParseTextMessage(data)
			switch headers["Path"] {
			case "turn.end":
				if audio.Len() == 0 {
					return nil, fmt.Errorf("edge tts finished without audio")
				}
				return audio.Bytes(), nil
			case "audio.metadata", "response", "turn.start", "":
				// Metadata and turn markers carry no audio payload.
			default:
				return nil, fmt.Errorf("edge tts unexpected message path %q", headers["Path"])
			}
		}
	}
}

func edgeParseBinaryMessage(data []byte) (map[string]string, []byte, error) {
	if len(data) < 2 {
		return nil, nil, fmt.Errorf("edge tts binary frame missing header length")
	}
	headerLen := int(binary.BigEndian.Uint16(data[:2]))
	if headerLen+2 > len(data) {
		return nil, nil, fmt.Errorf("edge tts binary header out of range")
	}
	return edgeParseHeaders(data[2 : 2+headerLen]), data[2+headerLen:], nil
}

func edgeParseTextMessage(data []byte) (map[string]string, []byte) {
	idx := bytes.Index(data, []byte("\r\n\r\n"))
	if idx < 0 {
		return map[string]string{}, data
	}
	return edgeParseHeaders(data[:idx]), data[idx+4:]
}

func edgeParseHeaders(raw []byte) map[string]string {
	headers := map[string]string{}
	for _, line := range strings.Split(string(raw), "\r\n") {
		if line == "" {
			continue
		}
		key, value, ok := strings.Cut(line, ":")
		if !ok {
			continue
		}
		headers[strings.TrimSpace(key)] = strings.TrimSpace(value)
	}
	return headers
}

func edgeTimestamp(t time.Time) string {
	return t.UTC().Format("Mon Jan 02 2006 15:04:05 GMT+0000 (Coordinated Universal Time)")
}

func edgeRandomHex(n int) (string, error) {
	buf := make([]byte, n)
	if _, err := rand.Read(buf); err != nil {
		return "", fmt.Errorf("edge tts random: %w", err)
	}
	return hex.EncodeToString(buf), nil
}

func edgeRemoveIncompatibleChars(text string) string {
	out := make([]rune, 0, len(text))
	for _, r := range text {
		if (r >= 0 && r <= 8) || (r >= 11 && r <= 12) || (r >= 14 && r <= 31) {
			out = append(out, ' ')
			continue
		}
		out = append(out, r)
	}
	return string(out)
}

func edgeSplitText(text string) []string {
	cleaned := edgeRemoveIncompatibleChars(text)
	escaped := strings.NewReplacer("&", "&amp;", "<", "&lt;", ">", "&gt;").Replace(cleaned)
	data := []byte(escaped)
	const limit = 4096
	var chunks []string
	start := 0
	for len(data)-start > limit {
		window := data[start : start+limit]
		split := bytes.LastIndexByte(window, '\n')
		if split < 0 {
			split = bytes.LastIndexByte(window, ' ')
		}
		if split < 0 {
			split = edgeSafeUTF8Split(window)
		}
		split = edgeAdjustForXMLEntity(window, split)
		if split <= 0 {
			split = edgeSafeUTF8Split(window)
		}
		if split <= 0 {
			split = limit
		}
		if chunk := strings.TrimSpace(string(window[:split])); chunk != "" {
			chunks = append(chunks, chunk)
		}
		start += max(1, split)
	}
	if chunk := strings.TrimSpace(string(data[start:])); chunk != "" {
		chunks = append(chunks, chunk)
	}
	return chunks
}

func edgeSafeUTF8Split(window []byte) int {
	for split := len(window); split > 0; split-- {
		if utf8.Valid(window[:split]) {
			return split
		}
	}
	return 0
}

func edgeAdjustForXMLEntity(window []byte, split int) int {
	for split > 0 {
		amp := bytes.LastIndexByte(window[:split], '&')
		if amp < 0 {
			break
		}
		if bytes.IndexByte(window[amp:split], ';') >= 0 {
			break
		}
		split = amp
	}
	return split
}
