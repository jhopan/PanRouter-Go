### Fixed
- **Media provider pages now ask for a cookie for web-cookie providers.**
  - `MediaProviderDetail.svelte` used a hardcoded `API Key / Token` field, sent `authType: "apikey"` and the wrong `key` field, so adding `gemini-web` or `chatgpt-web` from the Image or Video page stored an empty credential.
  - It now uses `mediaCredentialKind()` (`authType: "cookie"` for web-cookie providers), sends `apiKey`, shows the provider's cookie hint, and offers the throwaway-browser and Chrome-import buttons for Gemini Web.
  - `ProviderDetailView.svelte` labels cookie providers as `Cookie` instead of `API Key` and shows the `Cookie` auth badge.
  - Added `mediaTypes.test.ts` for the cookie/apikey classification.
  - Verified: `bun test src/components/media/mediaTypes.test.ts` (2 pass), `bun run ratchet:svelte` (0 unresolved, 65 errors vs baseline 71), `bunx oxlint --deny-warnings`, `bun run build`.
