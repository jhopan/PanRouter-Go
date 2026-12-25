### ChatGPT Web chat + image and Gemini Web video

- Added the `chatgpt-web` (`cg`) web-cookie provider with chat and image service kinds:
  - Chat: plain-HTTP ChatGPT web conversation flow (session token, Sentinel prepare/requirements + PoW, `/f/conversation` SSE, conversation polling).
  - Image: ChatGPT `picture_v2` flow (`/f/conversation` with `system_hints`, file/sediment resolution, authenticated file download).
  - Added cookie validation through `/api/auth/session`.
- Added `gemini-web` video support (`gemini-web/gemini-video`):
  - StreamGenerate media turn (`inner[49]=11`, aspect slot `inner[55]`), hNvQHb history polling, response-data download link selection, and MP4/protobuf extraction.
  - Registered Gemini Web for the `video` service kind and added `gemini-video` to the catalog/frontend.
- Updated model catalogs, aliases, capabilities, frontend artwork alias, and tests.
- Verified: `go test ./internal/providers/ -count=1`, targeted executor/media/dashboard tests, `go build ./...`, `bun test src/lib/models.test.ts`, `bun run ratchet:svelte`, `bunx oxlint --deny-warnings`, `bun run build`.
