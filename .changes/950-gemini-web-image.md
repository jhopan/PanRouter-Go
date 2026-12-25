### Gemini Web image generation

- Added a Gemini Web image lane for `POST /v1/images/generations` (`gemini-web/gemini-image`). Gemini Web has no separate image API; the lane sends the prompt through the existing `StreamGenerate` chat turn and extracts generated image URLs from `candidate[12]` frames.
- Downloads generated images through the existing stealth/session cookie stack, follows redirects with cookies preserved, retries a full-size URL suffix when needed, and returns `b64_json` plus `mime_type`.
- Added `gemini-image` to the Gemini Web catalog, marked it as an image model, and registered the provider for image service kind.
- Verified: `go test ./internal/proxy/executor/ -run "GeminiWeb" -count=1`; `go test ./internal/handlers/media/ -run "GeminiWeb|GeminiImage|HandleImages" -count=1`; `go test ./internal/providers/ -run "TestBrowserLoginProvidersInCatalog|TestGetProviderModelKind" -count=1`; `go build ./...`; frontend `bun run ratchet:svelte`, `bunx oxlint --deny-warnings`, and `bun run build`.
