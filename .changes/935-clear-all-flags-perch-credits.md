### Added
- **"Clear all flags (all providers)" button in Settings, backed by
  `POST /admin/health/reset-all`.** A database restored from another server
  carries every old block flag with it: per-model locks, cooldowns, ban parks,
  error text, backoff counters, Antigravity verification flags, and persisted
  quota caches. The new action clears all of them in one click and leaves
  credentials and routing settings intact:
  - `db.Repo.ClearAllConnectionFlags` clears every `providerConnections.data`
    block field (`modelLock_*`, `rateLimitedUntil`, `quotaExhaustedUntil`,
    `oauthLockedUntil`, `accountLockedUntil`, `bannedUntil`, `banReason`,
    `errorCode`, `lastError`, `lastErrorAt`), resets backoff/OAuth/ban counters
    to 0, and sets `status`/`testStatus` to `active`.
  - `chat.ClearAllBlockCaches` drops the in-memory Antigravity eligibility/quota/
    revalidate caches, Codex quota cache, Kiro/MiniMax caps, and deletes the
    persisted KV rows in `antigravity_ineligible`, `ag_quota`, `kiro_cap` and
    `minimax_cap`.
- **Perch credit and limit rows in the Quota Tracker.** `fetchPerchUsage` reads
  `GET /api/perchai/account` with the CLI identity and surfaces the plan, the
  Roost 5-hour and weekly USD caps (with `window7dNextFreedAt` as reset), the
  monthly points limit (`usage.monthly_pt` entitlement vs `weeklyPt` usage), and
  the purchased `creditBalancePt` as a `Credit balance` row. Perch connections
  previously had no usage fetcher, so the tracker showed nothing for them.

Verification: `go test ./internal/db/ ./internal/handlers/chat/
./internal/handlers/dashboard/ ./internal/handlers/ ./internal/proxy/executor/
./internal/proxy/`, `go build ./...`, `bun run ratchet:svelte`,
`bunx oxlint --deny-warnings`, `bun run build`.

Also updated the Qoder validate test to expect `api2.qoder.sh`.
