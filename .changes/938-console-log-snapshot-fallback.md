### Fixed
- **Console Log page now shows the buffered snapshot even when the live SSE
  stream is buffered or blocked, and surfaces the stream error instead of
  silently showing an empty page.**
  - `TerminalView.svelte` reads `GET /api/translator/console-logs` before
    opening `/api/translator/console-logs/stream`; the JSON snapshot renders
    rows immediately, then the SSE stream appends live lines. A failed stream
    shows an amber banner with the error and retries every 5s.
  - `HandleConsoleLogsStream` always sends the `init` event (empty entries when
    the buffer is empty) so a connected client can tell the stream is live.

Diagnosis: on `vps-jhopanneva` the buffer held lines (level `debug`), and a
direct request to `/api/translator/console-logs` and `/api/translator/console-logs/stream`
returned the snapshot and `init` event correctly; the page relied on SSE alone
and swallowed stream failures.

Verification: `go test ./internal/handlers/ -run Console`, `go build ./...`,
`bun run ratchet:svelte`, `bunx oxlint --deny-warnings`, `bun run build`.
