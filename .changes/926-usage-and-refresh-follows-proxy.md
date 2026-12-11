### Fixed
- **Usage checks, `check-release`, and OAuth token refreshes now follow the connection's proxy/relay pool**
  (PanRouter `route.js` / `getUsageForProvider(..., proxyOptions)` parity).
  - `ChatHandler.ResolveClientForStoredConnection` (`internal/handlers/chat/connections_proxy.go`)
    exposes the same proxy pool, provider-level fallback, edge relay (`RelayTransport`),
    and legacy proxy resolution used by chat.
  - `HandleGetConnectionUsage`, `checkAndRelease`, `runUsageRefresh`, `usageDo`,
    `usage_free_pi.go`, and `usage_freebuff.go` (`internal/handlers/dashboard/`)
    resolve and route through that client via request context, refusing to fall
    back to the host IP when a bound pool is inactive or missing.
  - `refreshOAuthLocked` (`internal/handlers/chat/gemini_handler.go`) and
    `oauth.StartBackgroundRefresh` (`internal/proxy/oauth/background.go`, wired in
    `internal/app/server.go`) now route OAuth token refreshes through the
    connection's resolved proxy/relay client as well.
  - `revalidateAntigravitySkips` (`internal/handlers/chat/connections.go`),
    `Test Connection` (`internal/handlers/dashboard/connection_probe.go`,
    switching edge relays onto `proxy.RelayTransport` so probes without a
    custom `baseUrl` like Antigravity and Netlify function paths work and
    respect `proxy.ForbidsDirectReplay`), and the Claude/Codex/GLM reset-credit
    handlers (`usage_claude_reset.go`, `usage_codex_reset.go`,
    `usage_glm_reset.go`) now follow the connection's proxy/relay pool as well.

### Verified
- `TestHandleGetConnectionUsage_AndCheckRelease_RouteViaProxyPool` pins edge-relay
  routing across OAuth refresh, `loadCodeAssist`, `fetchAvailableModels`,
  `retrieveUserQuotaSummary`, and `check-release`, and verifies an inactive bound
  pool leaks zero direct calls.
- `TestRefreshBackgroundConnection_UsesClientResolver` pins background refresh
  egress resolution and fail-closed refusal on resolver errors.
- `TestTestConnection_AntigravityRelayedWithoutCustomBaseURL` pins relayed
  `Test Connection` probing for Antigravity connections with no custom `baseUrl`.
