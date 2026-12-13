### Added
- **Quota Tracker: a "check & release" button on every connection row.**
  The dashboard could not reach `POST /api/usage/{id}/check-release` at all —
  the endpoint existed with no caller. The row action re-reads the provider's
  live quota and lifts the local block only when the account is really serving
  again (a refusal reports its reason on the row), then refreshes the row.
  - `web/src/api/client.ts`: `checkReleaseUsage(connectionId)`.
  - `web/src/components/QuotaTrackerView.svelte`: `lock_open` row action beside
    Refresh, with `checkingReleaseId` state and the refusal reason surfaced
    through the existing per-row error channel (upstream
    `ProviderLimits/index.js` parity).

### Fixed
- **Antigravity "check & release" now actually lifts `reason=quota cache`.**
  The release path cleared the ineligible flag and the DB locks but left the
  in-memory quota cache — the rows the connection selector skips on and logs as
  `quota cache` — so a verified-healthy account stayed parked until its reset
  date while the button reported success. `chat.ClearAntigravityConnectionQuota`
  (`internal/handlers/chat/antigravity_quota.go`) now drops that connection's
  cached quota rows, roster and strike blocks, and
  `checkAndRelease` (`internal/handlers/dashboard/usage_release.go`) calls it on
  the healthy path.

### Verified
- `TestCheckReleaseClearsTheAntigravityQuotaCache` (`internal/handlers/dashboard/usage_antigravity_test.go`).
