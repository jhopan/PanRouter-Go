### Fixed
- **Expired quota/rate-limit errors clear automatically when reset time passes**:
  - Added `Repo.ClearExpiredConnectionErrors` (`internal/db/clear_flags.go`) to clear stale `quotaExhaustedUntil`, `rateLimitedUntil`, `lastError`, `errorCode`, `lastErrorAt`, and reset `testStatus`/`status` to `active` once the reset instant has passed and no other block remains (live cooldown, ban, OAuth lock, model lock, or `reauth_required`).
  - Dashboard listings (`GET /api/connections` and `GET /api/providers/client`) now run this cleanup before returning rows, so Agnes keys whose daily reset has passed no longer show `Quota Exhausted (429)` in the UI.
  - Verified: `go test ./internal/db/ ./internal/handlers/dashboard/ -run "TestClearExpiredConnectionErrors|TestHandleGetConnections_ClearsExpiredQuotaError"`.
