### Fixed
- **Zed Cloud (`zd/gpt-5.6-luna`, `zd/gpt-6-luna`, and wrapped streams) no longer fail with `502 upstream event stream carried no completion chunk`.**
  Live probes against `cloud.zed.dev/completions` showed two wire mismatches in
  `internal/proxy/executor/zed_stream.go` and `zed.go`:
  1. `cloud.zed.dev/completions` wraps every provider-native chunk inside
     `{"event": <chunk>}` and lifecycle/errors inside `{"status": ...}`, even
     without status-message opt-in headers. `zedJSONLToSSE` now unwraps
     `{"event": ...}` verbatim, turns `{"status": "stream_ended"}` into `[DONE]`,
     maps `{"status": {"failed": ...}}` to an `error` event so the real upstream
     reason surfaces, and drops transient `queued`/`started`/`keep_alive` frames.
  2. `zedResponsesProviderRequest` now forwards `reasoning` / `reasoning_effort`
     and strips `temperature`/`top_p` whenever reasoning is active (verified live:
     `gpt-5.6-luna` and `gpt-6-luna` reject `temperature` and `top_p` with
     `Unsupported parameter` when reasoning is set).
  3. Non-streaming `/v1/responses` calls (`IsResponsesClient`) now extract the
     terminal `response.completed` object cleanly via `zedExtractCompletedResponse`.

### Verified
- `go test ./internal/proxy/executor/ -run 'Zed'` and `go build ./...`.
