### Antigravity: clear stale verification parks automatically

- `GET /api/usage/{id}` now calls `ClearConnectionVerificationPark` when the live Antigravity reading is healthy or no-opinion, removing the 24h `rateLimitedUntil`, verification metadata, and error state that previously survived account verification.
- Successful requests (`ClearConnectionRateLimit`) now remove `providerSpecificData.verificationReason`/`verificationUrl` and restore `testStatus=active`.
- `ClearExpiredConnectionErrors` now clears expired verification parks and removes their verification metadata.
- Verified: targeted `internal/db`, `internal/handlers/dashboard` tests pass.
