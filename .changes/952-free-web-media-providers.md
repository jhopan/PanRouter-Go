### Added
- **Free web media lanes wired into the dashboard**: `uc-web` (Uncensored Web,
  cookie) and `veoaifree-web` (Veo AI Free, no auth) now have registry entries
  with `image` and `video` service kinds, so they appear under Text to Image and
  Video. `grok-web` now declares `image` and `video` alongside `llm`.
- `web/src/lib/models.ts`: added `uc-web` and `veoaifree-web` model blocks with
  `kind` values, and tagged `grok-image` / `grok-video` with their kinds so the
  media detail pages list them.
- `web/src/components/connections/types.ts`: marked `uc-web` and `veoaifree-web`
  as artworkless (initials badge) since no PNG ships for them.
- `internal/providers/registry_aliases.go`: published `uc-web` as `uc` and
  `veoaifree-web` as `veo-free`.

Note: Google Flow is not wired as a provider. Its generation RPCs on
`flow.google.com` require a browser-minted single-use reCAPTCHA token (and a
signed-in Flow project); OmniRoute's `googleflow` handler is likewise disabled
with 501 for the same reason. Users running `gflow serve` can add it as an
OpenAI-compatible custom endpoint.

Verified: `go test ./internal/providers/ -count=1` (ok),
`go test ./internal/handlers/media/ -run "TestUcWeb|TestVeoFree|TestGrokWeb" -count=1` (ok),
`go test ./internal/handlers/dashboard/ -run TestValidate -count=1` (ok),
`bun run ratchet:svelte`, `bunx oxlint --deny-warnings`, `bun run build` (ok).
