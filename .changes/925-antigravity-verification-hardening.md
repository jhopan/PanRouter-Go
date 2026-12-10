### Fixed
- **Quota Tracker no longer fires `Refresh all` or auto-refresh on open.**
  `QuotaTrackerView.svelte` now starts with `autoRefresh = false` every time
  the view opens, removes the automatic `fetchQuotasFor` sweep on mount (seeding
  cached rows from `localStorage` instead), drops the `Refresh all` menu button,
  and skips disabled connections during manual timer refreshes so opening the
  dashboard with many Antigravity accounts never sends a burst of requests from
  one IP.
- **Park Antigravity `VALIDATION_REQUIRED` and `RESTRICTED_AGE` refusals for 24 hours.**
  Added provider-scoped 24h rules in `internal/providers/errorclassify.go`
  (PanRouter `errorConfig.js` / 9router PR #5688 parity) so chat 403 checkpoints
  stop retrying every 2 minutes, and `gemini_handler.go` now feeds 403
  eligibility verdicts directly into `RecordAntigravityEligibility`.
- **Match PanRouter Hub wire format on Antigravity quota and `loadCodeAssist` calls.**
  `usage_providers.go` (`fetchAntigravitySubInfo` / `antigravityDashboardHeaders`)
  and `antigravity_quota.go` (`RefreshAntigravityQuota` / `FetchAntigravityWeeklyQuota`)
  now send `{"metadata":{"ideType":"ANTIGRAVITY"}}` without `mode: 1` or
  `X-Client-Name`/`X-Client-Version`, and `fetchAntigravityProjectID` skips
  `onboardUser` when `loadCodeAssist` already reports `ineligibleTiers`.
