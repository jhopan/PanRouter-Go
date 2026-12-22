### Text to Image: add binary output and image format controls

- Added image generation controls in the Text to Image example card: response format (`url` / `b64_json`), codec (`png` / `jpeg` / `webp`), and output delivery (`JSON (Base64)` / `Binary File`).
- `POST /v1/images/generations?response_format=binary` now returns raw image bytes with the requested MIME type and filename, matching PanRouter's `imageGenerationCore` binary output behavior.
- Image JSON responses now render a preview and download link in the dashboard.
- Verified: `go test ./internal/handlers/media/ -count=1`; `bun run ratchet:svelte`; `bunx oxlint --deny-warnings`; `bun run build`.
