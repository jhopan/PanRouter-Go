package media

import (
	"context"
	"encoding/base64"
	json "encoding/json/v2"
	"net"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/gorilla/websocket"

	"panrouter/proxy/internal/db"
	"panrouter/proxy/internal/handlers/chat"
)

func TestTTS_EdgeTTS_Success(t *testing.T) {
	oldURL := edgeTTSWSSURL
	defer func() { edgeTTSWSSURL = oldURL }()

	audioPayload := []byte("fake-mp3-audio")
	longText := strings.Repeat("Hello test ", 30)
	var gotSSML string
	upgrader := websocket.Upgrader{CheckOrigin: func(*http.Request) bool { return true }}
	mockServer := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if got := r.URL.Query().Get("Sec-MS-GEC"); !strings.Contains(got, "-") {
			t.Errorf("expected v2 Sec-MS-GEC token, got %q", got)
		}
		if got := r.URL.Query().Get("Sec-MS-GEC-Version"); got != edgeSecMSGECVersion {
			t.Errorf("Sec-MS-GEC-Version = %q, want %q", got, edgeSecMSGECVersion)
		}
		conn, err := upgrader.Upgrade(w, r, nil)
		if err != nil {
			t.Errorf("upgrade: %v", err)
			return
		}
		defer conn.Close()
		_, config, err := conn.ReadMessage()
		if err != nil {
			t.Errorf("read speech.config: %v", err)
			return
		}
		if !strings.Contains(string(config), "Path:speech.config") {
			t.Errorf("missing speech.config path: %s", config)
		}
		_, ssml, err := conn.ReadMessage()
		if err != nil {
			t.Errorf("read ssml: %v", err)
			return
		}
		gotSSML = string(ssml)
		header := []byte("Path:audio\r\nContent-Type:audio/mpeg\r\n")
		frame := make([]byte, 2+len(header)+len(audioPayload))
		frame[0] = byte(len(header) >> 8)
		frame[1] = byte(len(header))
		copy(frame[2:], header)
		copy(frame[2+len(header):], audioPayload)
		_ = conn.WriteMessage(websocket.BinaryMessage, frame)
		_ = conn.WriteMessage(websocket.TextMessage, []byte("Path:turn.end\r\n\r\n"))
	}))
	defer mockServer.Close()
	edgeTTSWSSURL = "ws://" + strings.TrimPrefix(mockServer.URL, "http://") + "/edge/v1"

	database, cleanup := setupMultimodalTestDB(t)
	defer cleanup()
	handler := newTestMediaHandler(db.NewRepo(database))

	reqBody := `{"model":"edge-tts/en-US-AriaNeural/alloy","input":` + string(mustJSONMarshal(t, longText)) + `,"response_format":"json"}`
	req := httptest.NewRequest("POST", "/v1/audio/speech?response_format=json", strings.NewReader(reqBody))
	req.Header.Set("Content-Type", "application/json")
	rec := httptest.NewRecorder()

	handler.HandleAudioSpeech(rec, req)

	if rec.Code != http.StatusOK {
		t.Fatalf("expected 200, got %d: %s", rec.Code, rec.Body.String())
	}
	var out struct {
		Format string `json:"format"`
		Audio  string `json:"audio"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &out); err != nil {
		t.Fatalf("decode response: %v", err)
	}
	if out.Format != "mp3" {
		t.Errorf("format = %q, want mp3", out.Format)
	}
	decoded, err := base64.StdEncoding.DecodeString(out.Audio)
	if err != nil {
		t.Fatalf("decode audio: %v", err)
	}
	if string(decoded) != string(audioPayload) {
		t.Errorf("audio = %q, want %q", decoded, audioPayload)
	}
	if !strings.Contains(gotSSML, "Microsoft Server Speech Text to Speech Voice (en-US, AriaNeural)") {
		t.Errorf("SSML missing full Edge voice name: %s", gotSSML)
	}
	if !strings.Contains(gotSSML, strings.TrimSpace(longText)) {
		t.Errorf("SSML truncated long text: got %d bytes, want %d", len(gotSSML), len(longText))
	}
}

func TestTTS_EdgeTTS_RetriesTransientReset(t *testing.T) {
	oldURL := edgeTTSWSSURL
	oldDelay := edgeTTSRetryDelay
	defer func() {
		edgeTTSWSSURL = oldURL
		edgeTTSRetryDelay = oldDelay
	}()
	edgeTTSRetryDelay = time.Millisecond

	audioPayload := []byte("retry-audio")
	var mu sync.Mutex
	attempts := 0
	upgrader := websocket.Upgrader{CheckOrigin: func(*http.Request) bool { return true }}
	mockServer := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		attempts++
		n := attempts
		mu.Unlock()
		conn, err := upgrader.Upgrade(w, r, nil)
		if err != nil {
			return
		}
		if n == 1 {
			_ = conn.UnderlyingConn().Close()
			return
		}
		defer conn.Close()
		if _, _, err := conn.ReadMessage(); err != nil {
			return
		}
		if _, _, err := conn.ReadMessage(); err != nil {
			return
		}
		header := []byte("Path:audio\r\nContent-Type:audio/mpeg\r\n")
		frame := make([]byte, 2+len(header)+len(audioPayload))
		frame[0] = byte(len(header) >> 8)
		frame[1] = byte(len(header))
		copy(frame[2:], header)
		copy(frame[2+len(header):], audioPayload)
		_ = conn.WriteMessage(websocket.BinaryMessage, frame)
		_ = conn.WriteMessage(websocket.TextMessage, []byte("Path:turn.end\r\n\r\n"))
	}))
	defer mockServer.Close()
	edgeTTSWSSURL = "ws://" + strings.TrimPrefix(mockServer.URL, "http://") + "/edge/v1"

	audio, err := SynthesizeEdgeTTS(context.Background(), nil, "hello", "en-US-AriaNeural")
	if err != nil {
		t.Fatalf("synthesize after transient reset: %v", err)
	}
	if string(audio) != string(audioPayload) {
		t.Errorf("audio = %q, want %q", audio, audioPayload)
	}
	mu.Lock()
	got := attempts
	mu.Unlock()
	if got != 2 {
		t.Errorf("attempts = %d, want 2 (one reset, one success)", got)
	}
}

func TestEdgePreferIPv4(t *testing.T) {
	got := edgePreferIPv4([]net.IPAddr{
		{IP: net.ParseIP("2620:1ec:33::10")},
		{IP: net.ParseIP("20.42.65.10")},
		{IP: net.ParseIP("2603:1030::1")},
		{IP: net.ParseIP("13.107.42.14")},
	})
	want := []string{"20.42.65.10", "13.107.42.14", "2620:1ec:33::10", "2603:1030::1"}
	if len(got) != len(want) {
		t.Fatalf("len = %d, want %d", len(got), len(want))
	}
	for i := range want {
		if got[i].IP.String() != want[i] {
			t.Errorf("order[%d] = %s, want %s", i, got[i].IP, want[i])
		}
	}
}

func TestEdgeSplitText_SplitsLongTextAtBoundary(t *testing.T) {
	text := strings.Repeat("kata ", 2000)
	chunks := edgeSplitText(text)
	if len(chunks) < 2 {
		t.Fatalf("expected multiple chunks for %d bytes, got %d", len(text), len(chunks))
	}
	for i, chunk := range chunks {
		if len(chunk) > 4096 {
			t.Errorf("chunk %d is %d bytes, want <= 4096", i, len(chunk))
		}
		if strings.TrimSpace(chunk) == "" {
			t.Errorf("chunk %d is empty", i)
		}
	}
}

func TestTTS_Nvidia_Transform(t *testing.T) {
	mockNvidia := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Authorization") != "Bearer test-nv-key" {
			t.Errorf("expected Bearer test-nv-key, got %q", r.Header.Get("Authorization"))
		}
		var payload struct {
			Input struct {
				Text string `json:"text"`
			} `json:"input"`
			Voice string `json:"voice"`
			Model string `json:"model"`
		}
		if err := json.UnmarshalRead(r.Body, &payload); err != nil {
			t.Fatalf("decode nvidia payload: %v", err)
		}
		if payload.Input.Text != "Testing nvidia tts" {
			t.Errorf("expected input text 'Testing nvidia tts', got %q", payload.Input.Text)
		}
		if payload.Model != "fastpitch" {
			t.Errorf("expected model 'fastpitch', got %q", payload.Model)
		}
		w.Header().Set("Content-Type", "audio/wav")
		w.WriteHeader(http.StatusOK)
		w.Write([]byte("RIFF1234WAVEfmt "))
	}))
	defer mockNvidia.Close()

	database, cleanup := setupMultimodalTestDB(t)
	defer cleanup()

	connData, _ := json.Marshal(map[string]any{
		"apiKey": "test-nv-key",
	})
	if _, err := database.Exec(`INSERT INTO providerConnections (id, provider, authType, name, priority, isActive, data, createdAt, updatedAt) VALUES
		('conn-nv', 'nvidia', 'apikey', 'Nvidia Test', 1, 1, ?, '2026-07-18T00:00:00Z', '2026-07-18T00:00:00Z')`, string(connData)); err != nil {
		t.Fatalf("seed connection: %v", err)
	}

	repo := db.NewRepo(database)
	handler := newTestMediaHandler(repo)

	connData, _ = json.Marshal(map[string]any{
		"apiKey":  "test-nv-key",
		"baseUrl": mockNvidia.URL,
	})
	if _, err := database.Exec(`UPDATE providerConnections SET data = ? WHERE id = 'conn-nv'`, string(connData)); err != nil {
		t.Fatalf("point connection at mock: %v", err)
	}

	rec := httptest.NewRecorder()
	req := httptest.NewRequest("POST", "/v1/audio/speech", strings.NewReader(`{
		"model": "nvidia/fastpitch/alloy",
		"input": "Testing nvidia tts",
		"response_format": "json"
	}`))
	req.Header.Set("Content-Type", "application/json")

	modelInfo := &chat.ModelInfo{
		Provider: "nvidia",
		Model:    "fastpitch/alloy",
	}
	conn, err := repo.GetProviderConnectionByID("conn-nv")
	if err != nil || conn == nil {
		t.Fatalf("fetch conn: %v", err)
	}
	var cd chat.ConnectionData
	if err := json.Unmarshal([]byte(conn.Data), &cd); err != nil {
		t.Fatalf("parse conn data: %v", err)
	}
	status, msg, done := handler.tryNvidiaTTSConn(rec, req, []byte(`{}`), modelInfo, "Testing nvidia tts", "alloy", "json", conn, &cd)
	if !done || status != 0 {
		t.Fatalf("expected success, got status=%d msg=%s done=%v body=%s", status, msg, done, rec.Body.String())
	}
	var out map[string]any
	if err := json.Unmarshal(rec.Body.Bytes(), &out); err != nil {
		t.Fatalf("decode response: %v", err)
	}
	if out["format"] != "wav" {
		t.Errorf("expected wav envelope, got %v", out)
	}
}

func TestLiveTTS_Google(t *testing.T) {
	if testing.Short() {
		t.Skip("skipping live test in short mode")
	}
	client := &http.Client{Timeout: 10 * time.Second}
	audio, err := SynthesizeGoogleTTS(t.Context(), client, "Halo ini tes suara", "id")
	if err != nil {
		t.Logf("Google TTS err: %v", err)
		return
	}
	if len(audio) < 100 {
		t.Errorf("expected > 100 bytes, got %d", len(audio))
	}
}

func TestLiveTTS_Edge(t *testing.T) {
	if testing.Short() {
		t.Skip("skipping live test in short mode")
	}
	client := &http.Client{Timeout: 10 * time.Second}
	audio, err := SynthesizeEdgeTTS(t.Context(), client, strings.Repeat("Hello world ", 20), "en-US-AriaNeural")
	if err != nil {
		t.Logf("Edge TTS err: %v", err)
		return
	}
	if len(audio) < 100 {
		t.Errorf("expected > 100 bytes, got %d", len(audio))
	}
}

func mustJSONMarshal(t *testing.T, value any) []byte {
	t.Helper()
	out, err := json.Marshal(value)
	if err != nil {
		t.Fatalf("marshal: %v", err)
	}
	return out
}
