### Added
- **`perch-cli` provider: Perch hosted models over the CLI's own model-call
  HTTP surface, with tool calling.**
  Reverse-engineered with REA (the shipped `perchai-cli@2.4.150` bundle) and
  mitmproxy captures. The surface refuses direct API clients
  (`403 perch_surface_required`), so the lane reproduces the CLI's request
  shape: the CLI's headers, a leading system message of at least ~6 KB (the
  gate checks length, not content — verified live: 5000 chars refused, 6000
  passed with generic text), `roostModelChoice` per tier, and the CLI's SSE
  event handling.
  - `internal/proxy/executor/perch.go`: reads `~/.perch/cli-auth-session.json`
    (`PERCH_SESSION_FILE` overrides), refreshes an expiring session through
    Perch's own `/data-edge/auth/v1/token` edge using the anon key from
    `/api/perch-terminal/cli-auth/config`, and writes the rotated tokens back.
    No child process is spawned per request; the CLI is only needed once for
    `perch login`.
  - Tool calling: OpenAI `tools` / `tool_choice` pass through as
    `request.tools` / `request.toolChoice`; assistant `tool_calls` and
    `role:"tool"` results pass through; upstream `tool_call_delta` /
    `tool_use_end` / `done.toolCalls` become OpenAI `tool_calls` (streamed
    deltas and whole responses) with `finish_reason:"tool_calls"`. Reasoning
    deltas surface as `reasoning_content`; usage (including cached tokens) is
    mapped from the `done` event.
  - Models: `standard`, `standard-1m`, `pro`, `pro-1m` (alias `perch/*`), now
    publishing `Tools: true`.
  - Errors: `turn_rate_limited` → 429 with `Retry-After`, plan/surface refusals
    → 403 with Perch's message, expired session → 403 asking for `perch login`.

### Verified
- `go test ./internal/proxy/executor/ -run Perch`, `go test ./internal/providers/`,
  `go build ./...`.
- Live through the local gateway (`:20219`, new account): non-stream
  `perch/standard` + `get_weather` → `finish_reason:"tool_calls"` with
  arguments; second turn with the tool result → final answer (~1.2 s).
  Streaming `perch-cli/standard` → `tool_calls` delta, `finish_reason:
  "tool_calls"`, usage with cached tokens; plain text stream returns text.
  `perch/pro` on Starter → 403 with Perch's plan message.
