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

### Verified
- `TestHandleGetConnectionUsage_AndCheckRelease_RouteViaProxyPool` pins edge-relay
  routing across OAuth refresh, `loadCodeAssist`, `fetchAvailableModels`,
  `retrieveUserQuotaSummary`, and `check-release`, and verifies an inactive bound
  pool leaks zero direct calls.
- `TestRefreshBackgroundConnection_UsesClientResolver` pins background refresh
  egress resolution and fail-closed refusal on resolver errors.
