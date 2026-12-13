### Changed
- **TokenHarbor `free_tier_limit_reached` now marks the connection exhausted and deactivates it (`isActive = 0`).**
  TokenHarbor changed exhausted free accounts to return HTTP 429
  `code: "free_tier_limit_reached"` (`"Free allowance isn't available for this account at the moment..."`)
  with no rolling reset timestamp (verified live 2026-12-13: accounts past their
  old weekly `quotaExhaustedUntil` still return this refusal).
  - Added `{Provider: "tokenharbor", Text: "free_tier_limit_reached", Quota: true}`
    in `internal/providers/errorclassify.go`.
  - `parkQuotaExhausted` (`internal/handlers/chat/retry_after.go`) now marks the
    connection exhausted (`LockConnectionQuotaExhausted`) and sets `isActive = 0`
    (`SetConnectionStatus(connID, false)`) when `isTokenharborFreeAllowanceUnavailable`
    matches with no future rolling reset, while leaving timed rolling-7-day accounts
    and 402 paid-model refusals active.

### Verified
- `TestTokenharborFreeTierLimitReachedDeactivatesConnection` and
  `TestTokenharborRollingAndPaidRefusalsKeepConnectionActive` in
  `internal/handlers/chat/quota_exhausted_until_test.go`.
