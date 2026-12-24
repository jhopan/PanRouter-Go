### Edge TTS: retry transient WebSocket resets

- `synthesizeEdgeChunk` now retries transient Edge Read Aloud failures (TCP reset/abort, EOF, timeout, WebSocket abnormal close, HTTP 429/5xx handshake) up to 3 attempts with exponential backoff, while still returning immediately on non-retryable 4xx or once partial audio has arrived.
- Direct Edge TTS connections now prefer IPv4 addresses before IPv6, since Edge's IPv6 path intermittently reset before the first audio frame; proxy connections keep their configured dialer.
- Verified: `go test ./internal/handlers/media/ -run "TestTTS_EdgeTTS|TestEdgeSplitText" -count=1`, `go test ./internal/handlers/media/ -run TestLiveTTS_Edge -count=1`, `go test ./internal/handlers/media/ -count=1`, and `go build ./internal/handlers/media/`.
