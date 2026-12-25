### Fixed
- **Gemini Web quota/session paths now accept Cookie-Editor JSON exports.**
  `geminiWebSessionForCredential` now normalizes the pasted credential with
  `geminiWebCookieHeader`, so quota reads and other credential-keyed sessions
  share the same expanded cookie header as chat and image turns. Previously a
  JSON export was used verbatim as the Cookie value, causing newline warnings
  and anonymous session behavior in those paths.
- Added `TestGeminiWebCookieHeaderExpandsCookieEditorJSON` and
  `TestGeminiWebSessionForCredentialNormalizesCookieJSON`.
- Verified live image generation against `gemini.google.com` with a fresh
  incognito cookie export: one JPEG image was returned (~34 KB base64).
