### Added
- **Perch sign-in from the dashboard (Google or GitHub), no CLI install.**

Perch's hosted models now live in the OAuth provider group: **Providers →
Perch → Continue with Google/GitHub**. The gateway follows the CLI's own PKCE
login (`perchai-cli@2.4.150`): it returns the app's
`/api/perch-terminal/cli-auth/start` URL with the S256 challenge, exchanges the
returned code through Perch's data-edge proxy
(`{app}/data-edge/auth/v1/token?grant_type=pkce`) with the project's publishable
key, and stores the access/refresh pair as a normal `oauth` connection.

- `internal/handlers/oauth/perch_pkce.go`: authorize (provider + loopback
  redirect + challenge), token exchange, and the two login choices. The generic
  PKCE exchange routes Perch through the data-edge proxy; the stored blob keeps
  `accessToken`/`refreshToken`/`expiresAt`/`email` and the chosen login provider
  (no mirrored `apiKey`, so a refreshed token is never shadowed by a stale copy).
- `internal/proxy/oauth/perch.go`: refresh through
  `/data-edge/auth/v1/token?grant_type=refresh_token`, registered for
  `perch-cli`, so the existing lazy and background refresh loops keep the
  connection alive.
- `internal/proxy/executor/perch.go`: a turn prefers the connection's access
  token (`req.APIKey`) and falls back to `~/.perch/cli-auth-session.json` only
  when no connection is present.
- Provider metadata: Perch is `category: oauth`, `authType: oauth`,
  `noAuth: false`; the connection probe uses Perch's own public-model read.
- Dashboard: a Google/GitHub chooser before the PKCE popup; the callback path
  reuses the existing PKCE exchange.

Verification: `go test ./internal/handlers/oauth/ -run Perch`,
`go test ./internal/proxy/executor/ -run Perch`,
`go test ./internal/proxy/oauth/`, `go test ./internal/handlers/oauth/`,
`bun run ratchet:svelte` (0 unresolved, 72 errors = baseline), `bun run build`,
`go build ./...`; live with a synthetic OAuth-style connection: a plain
`perch/standard` turn and a tool-call turn both returned 200 through the
gateway.
