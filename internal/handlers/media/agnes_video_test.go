package media

import (
	json "encoding/json/v2"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	"panrouter/proxy/internal/db"
)

func TestAgnesVideoSecondsClamps(t *testing.T) {
	tests := []struct {
		name string
		in   any
		want int
	}{
		{name: "default", in: nil, want: 5},
		{name: "below minimum", in: 1.0, want: 4},
		{name: "minimum", in: 4.0, want: 4},
		{name: "middle", in: 8.0, want: 8},
		{name: "maximum", in: 12.0, want: 12},
		{name: "above maximum clamps", in: 30.0, want: 12},
		{name: "string seconds", in: "10", want: 10},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if got := agnesVideoSeconds(tt.in); got != tt.want {
				t.Errorf("agnesVideoSeconds(%v) = %d, want %d", tt.in, got, tt.want)
			}
		})
	}
}

func TestHandleVideoGenerations_AgnesCreatesPollsAndClamps(t *testing.T) {
	prevInterval, prevWait := agnesVideoPollInterval, agnesVideoMaxWait
	agnesVideoPollInterval = time.Millisecond
	agnesVideoMaxWait = time.Minute
	defer func() {
		agnesVideoPollInterval, agnesVideoMaxWait = prevInterval, prevWait
	}()

	var mu sync.Mutex
	var createPayload map[string]any
	var pollQueries []string
	pollCount := 0

	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		switch r.URL.Path {
		case "/v1/videos":
			if r.Method != http.MethodPost {
				t.Errorf("create method = %s, want POST", r.Method)
			}
			if got := r.Header.Get("Authorization"); got != "Bearer sk-agnes" {
				t.Errorf("Authorization = %q, want Bearer sk-agnes", got)
			}
			raw, _ := io.ReadAll(r.Body)
			_ = json.Unmarshal(raw, &createPayload)
			_, _ = w.Write([]byte(`{"id":"task_agnes_1","video_id":"task_agnes_1","status":"queued"}`))
		case "/agnesapi":
			mu.Lock()
			pollCount++
			n := pollCount
			pollQueries = append(pollQueries, r.URL.RawQuery)
			mu.Unlock()
			if n == 1 {
				_, _ = w.Write([]byte(`{"status":"in_progress","progress":50}`))
				return
			}
			_, _ = w.Write([]byte(`{"status":"completed","progress":100,"url":"https://example.com/agnes.mp4"}`))
		default:
			t.Errorf("unexpected path %s", r.URL.Path)
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	defer upstream.Close()

	database, cleanup := setupMultimodalTestDB(t)
	defer cleanup()
	data, _ := json.Marshal(map[string]any{"apiKey": "sk-agnes", "baseUrl": upstream.URL})
	if _, err := database.Exec(`INSERT INTO providerConnections (id, provider, authType, name, priority, isActive, data, createdAt, updatedAt) VALUES
		('conn-agnes', 'agnes', 'apikey', 'Agnes Test', 1, 1, ?, '2026-12-24T00:00:00Z', '2026-12-24T00:00:00Z')`, string(data)); err != nil {
		t.Fatalf("seed agnes connection: %v", err)
	}

	handler := newTestMediaHandler(db.NewRepo(database))
	body := `{"model":"agnes/agnes-video-2.5-flash","prompt":"a cat on a windowsill","seconds":99,"size":"1080P","aspect_ratio":"9:16"}`
	req := httptest.NewRequest("POST", "/v1/videos/generations", strings.NewReader(body))
	req.Header.Set("Content-Type", "application/json")
	rec := httptest.NewRecorder()

	handler.HandleVideoGenerations(rec, req)

	if rec.Code != http.StatusOK {
		t.Fatalf("status = %d, want 200: %s", rec.Code, rec.Body.String())
	}
	var resp map[string]any
	if err := json.Unmarshal(rec.Body.Bytes(), &resp); err != nil {
		t.Fatalf("parse response: %v", err)
	}
	if resp["status"] != "completed" {
		t.Errorf("status = %v, want completed", resp["status"])
	}
	if resp["url"] != "https://example.com/agnes.mp4" {
		t.Errorf("url = %v, want https://example.com/agnes.mp4", resp["url"])
	}
	if data, ok := resp["data"].([]any); !ok || len(data) != 1 {
		t.Errorf("data = %v, want one video entry", resp["data"])
	}

	if createPayload["model"] != "agnes-video-2.5-flash" {
		t.Errorf("create model = %v, want agnes-video-2.5-flash", createPayload["model"])
	}
	if createPayload["seconds"] != "12" {
		t.Errorf("create seconds = %v, want 12 (clamped)", createPayload["seconds"])
	}
	if createPayload["mode"] != "text" {
		t.Errorf("create mode = %v, want text", createPayload["mode"])
	}
	if createPayload["size"] != "1080P" || createPayload["aspect_ratio"] != "9:16" {
		t.Errorf("create size/aspect = %v/%v, want 1080P/9:16", createPayload["size"], createPayload["aspect_ratio"])
	}

	mu.Lock()
	defer mu.Unlock()
	if pollCount < 2 {
		t.Errorf("poll count = %d, want at least 2", pollCount)
	}
	for _, q := range pollQueries {
		if !strings.Contains(q, "video_id=task_agnes_1") || !strings.Contains(q, "model_name=agnes-video-2.5-flash") {
			t.Errorf("poll query = %q, want video_id and model_name", q)
		}
	}
}

func TestHandleVideoGenerations_AgnesRetriesQueueFull(t *testing.T) {
	prevInterval, prevWait := agnesVideoPollInterval, agnesVideoMaxWait
	prevDelay, prevRetries := agnesVideoCreateRetryDelay, agnesVideoCreateRetries
	agnesVideoPollInterval = time.Millisecond
	agnesVideoMaxWait = time.Minute
	agnesVideoCreateRetryDelay = time.Millisecond
	agnesVideoCreateRetries = 3
	defer func() {
		agnesVideoPollInterval, agnesVideoMaxWait = prevInterval, prevWait
		agnesVideoCreateRetryDelay, agnesVideoCreateRetries = prevDelay, prevRetries
	}()

	createCalls := 0
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/v1/videos" {
			createCalls++
			if createCalls == 1 {
				w.WriteHeader(http.StatusServiceUnavailable)
				_, _ = io.WriteString(w, `{"code":"video_queue_full","message":"video queue is full, please retry later"}`)
				return
			}
			w.Header().Set("Content-Type", "application/json")
			_, _ = io.WriteString(w, `{"video_id":"task-retry"}`)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		_, _ = io.WriteString(w, `{"status":"completed","url":"https://example.com/retry.mp4"}`)
	}))
	defer upstream.Close()

	database, cleanup := setupMultimodalTestDB(t)
	defer cleanup()
	data, _ := json.Marshal(map[string]any{"apiKey": "sk-agnes", "baseUrl": upstream.URL})
	if _, err := database.Exec(`INSERT INTO providerConnections (id, provider, authType, name, priority, isActive, data, createdAt, updatedAt) VALUES
		('conn-agnes-retry', 'agnes', 'apikey', 'Agnes Test', 1, 1, ?, '2026-12-31T00:00:00Z', '2026-12-31T00:00:00Z')`, string(data)); err != nil {
		t.Fatalf("seed agnes connection: %v", err)
	}

	handler := newTestMediaHandler(db.NewRepo(database))
	req := httptest.NewRequest("POST", "/v1/videos/generations", strings.NewReader(`{"model":"agnes/agnes-video-2.5-flash","prompt":"a cat"}`))
	req.Header.Set("Content-Type", "application/json")
	rec := httptest.NewRecorder()
	handler.HandleVideoGenerations(rec, req)

	if rec.Code != http.StatusOK {
		t.Fatalf("status = %d, want 200: %s", rec.Code, rec.Body.String())
	}
	if createCalls != 2 {
		t.Errorf("create calls = %d, want 2", createCalls)
	}
}

func TestHandleVideoGenerations_AgnesMissingPromptIs400(t *testing.T) {
	database, cleanup := setupMultimodalTestDB(t)
	defer cleanup()
	handler := newTestMediaHandler(db.NewRepo(database))

	req := httptest.NewRequest("POST", "/v1/videos/generations", strings.NewReader(`{"model":"agnes/agnes-video-2.5-flash"}`))
	req.Header.Set("Content-Type", "application/json")
	rec := httptest.NewRecorder()

	handler.HandleVideoGenerations(rec, req)

	if rec.Code != http.StatusBadRequest {
		t.Fatalf("status = %d, want 400: %s", rec.Code, rec.Body.String())
	}
}
