### Fixed
- **Antigravity quota refusals now land in the provider's Error tab with the
  quota reset deadline, without opening the Quota Tracker.**

Free Antigravity accounts share one weekly Gemini bucket. A 429/409 refusal
such as `Individual quota reached ...` was classified as a model-scoped error
(`isModelQuotaText`), so the connection stayed `active` and only a per-model
lock was written — the account never showed up as limited. For Antigravity
Gemini models the refusal is now treated as an account quota park
(`isAntigravityAccountQuotaRefusal`), which writes `testStatus: unavailable`,
`quotaExhaustedUntil`/`rateLimitedUntil` at the weekly reset, and the
`Quota exhausted — resets <ISO>` lastError. Claude stays model-scoped (free
accounts do not get it).

The connection API now exposes `quotaExhaustedUntil`, `normalizeConnection`
keeps it, `isConnectionError` counts a live quota park as an error, and the
row badge shows `Quota resets in <time>` with the exact reset instant in the
tooltip instead of a generic `⏱` cooldown.

Also notes the Antigravity quota cache timing: restored from `ag_quota` at
startup, refreshed on a 409/429 (throttled to once per 30s per connection,
in-flight coalesced), revalidated at most every 5 minutes when a cached
exhausted bucket is about to skip an account, and read live by the Quota
Tracker on demand.

Verification: `go test ./internal/handlers/chat/ ./internal/handlers/dashboard/`,
`bun test src/components/connections/types.test.ts`, `bun run ratchet:svelte`,
`bunx oxlint --deny-warnings`, `bun run build`.
