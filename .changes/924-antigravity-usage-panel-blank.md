### Fixed
- **Antigravity accounts Google flagged showed no "needs verification" badge.**
  `fetchAntigravityDashboardUsage` carried the eligibility verdict on its failure
  returns only, so a reading that *succeeded* dropped it — and a
  `VALIDATION_REQUIRED` account reads successfully: `loadCodeAssist` answers 200
  with `ineligibleTiers` while `fetchAvailableModels` still returns models with
  `quotaInfo` (measured on 2026-12-08: 17 of 21 rows, 99.17% remaining). The
  operator saw a healthy-looking row, no badge, and no verification link.
  The verdict now rides on every return
  (`internal/handlers/dashboard/usage_providers.go`).
- **Antigravity usage panel stayed blank for accounts that had quota.** The
  panel picked its read path from the tier id (`paidTierID == ""` meant free
  tier) and parsed only the ids listed in `antigravityImportantModels`:
  measurements on 2026-12-08 show both halves were wrong for the current fleet:
  an account that was never onboarded reports `currentTier: null` while its
  catalogue already carries `quotaInfo` for 17 of 21 models (99.17% remaining),
  and the free-tier branch's `retrieveUserQuotaSummary` refuses exactly those
  accounts with `403 You do not have a valid license of this product`.
  The curated list also named Carbon, Argon, the 3.8 per-tier ids and Claude 4.6
  — none of which the catalogue serves any more — while missing every
  `gemini-4-hydrogen-*` and `gemini-3.8-flash-tiered`.
  The path is now chosen from the catalogue's own `quotaInfo`
  (`antigravityCatalogueHasModelQuota`), the curated list covers the ids the
  live catalogue answers with, and an empty result returns a message instead of
  an unexplained blank panel (`internal/handlers/dashboard/usage_providers.go`).
- **The panel claimed "Account active" for connections that were switched off.**
  `QuotaTrackerView.svelte` now says the connection is off instead, using the
  `isActive` it already computes for the toggle.

### Verified
- `go build ./...`, `go test ./internal/handlers/dashboard/` → ok.
- New tests: `TestFetchAntigravityDashboardUsage_CarriesVerdictWithRows`
  (fails with `ineligible = nil` without the fix above),
  `TestAntigravityImportantModelsCoversLiveCatalogue` (pins the list against the
  ids the live catalogue served with quota) and
  `TestAntigravityCatalogueHasModelQuota`.
- `cd web && bun run ratchet:svelte` → 0 unresolved identifiers, 72 errors
  (baseline 72).
