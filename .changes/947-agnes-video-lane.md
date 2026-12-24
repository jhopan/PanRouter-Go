### feat(agnes): add Agnes Video lane (max 12 seconds)

- Added `video` service kind to the Agnes provider and registered `agnes-video-2.5-flash`, `agnes-video-2.5`, and `agnes-video-3.0-preview` as video models in backend and dashboard catalogs.
- Added dedicated Agnes video handler for `POST /v1/videos/generations`: creates a task via `POST /v1/videos`, polls `GET /agnesapi?video_id=...&model_name=...`, and returns the completed video URL in both `url` and `data[0].url`.
- Duration is clamped to the supported range (minimum 4 seconds, maximum 12 seconds; default 5 seconds). Supports text, keyframe, and reference modes.
- Verified: `go test ./internal/handlers/media/ -count=1`; `go test ./internal/providers/ -run "TestAggregatorProviders|TestAgnes|TestGetProviderModelKind" -count=1`; `cd web && bun run build`.
