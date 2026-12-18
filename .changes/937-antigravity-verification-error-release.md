### Changed
- **Antigravity verification flags (`VALIDATION_REQUIRED` / `RESTRICTED_AGE`)
  now appear in the provider's Error tab and can be released manually without
  any quota refresh.**
  - `db.Repo.MarkConnectionVerificationRequired` writes `testStatus: error`,
    `status: error`, `errorCode: 403`, the verification `lastError`, the 24h
    `rateLimitedUntil`, and stores `providerSpecificData.verificationReason` /
    `verificationUrl`. Called from the chat fallback, the dashboard usage read
    and the check-release refusal path.
  - The connection API exposes `verificationReason` / `verificationUrl`; the
    Error row shows the reason badge and a `Verify` link when Google supplied
    one. `ReleaseConnectionBlocks` clears the verification metadata.
  - `POST /api/usage/{connectionId}/release?kind=quota|verification` releases
    locally with **no provider call**: `quota` drops the Antigravity/Codex/Kiro/
    MiniMax quota caches (including the persisted `ag_quota` row) and the
    connection blocks; `verification` drops the `antigravity_ineligible` flag
    (memory + KV) and the connection blocks. Releasing quota keeps a still-live
    verification error visible.
  - Quota Tracker's single "Check & release" button is replaced by two buttons:
    **Release quota block** and **Release verification flag**. Neither calls the
    quota API.

Verification: `go test ./internal/db/ ./internal/handlers/chat/
./internal/handlers/dashboard/`, `go build ./...`, `bun run ratchet:svelte`,
`bunx oxlint --deny-warnings`, `bun run build`.
