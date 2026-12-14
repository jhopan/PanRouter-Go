### Fixed
- **Free Pi could not be connected at all: no route table registered its
  handlers.** `HandleFreePiConsent`, `HandleFreePiInitiate`, `HandleFreePiPoll`,
  `HandleFreePiSessionReset`, `HandleGetFreePiAd` and `HandleFreePiImpression`
  all existed with unit tests that call them directly, but `mountOAuthRoutes`
  and the dashboard tables never registered a single one — so the dashboard's
  **Connect Free Pi** dialog fetched `/api/oauth/free-pi/consent`, received Go's
  own plain-text `404 page not found`, and rendered it verbatim as the terms
  text with an empty consent version beside it (`(version )`). The
  **Accept and sign in** button could only ever 404 too, and the ad gate
  (which upstream requires before serving a completion) was unreachable.
  - `mountOAuthRoutes` (`internal/handlers/router.go`) now registers
    `GET /api/oauth/free-pi/consent`, `POST /api/oauth/free-pi/initiate`,
    `POST /api/oauth/free-pi/poll` and `POST /api/oauth/free-pi/session/reset`
    (shared by the production and test route tables).
  - `SetupDashboardRoutes` and `dashboard.RegisterRoutes` now register
    `GET /api/free-pi/ad` and `POST /api/free-pi/ad/impression`.

### Verified
- `TestSetupServerRouter_FreePiConnectRoutesAreLive`
  (`internal/handlers/router_test.go`): drives the router production mounts and
  requires the consent gate to answer `200` with
  `version = providers.FreePiConsentVersion`, the device login to reach the
  handler's own `400`, an unknown poll session to answer `410`, and the ad gate
  to answer from its handler instead of the router.
- `go test ./internal/handlers/`, `go build ./...`,
  `go test -tags=integration ./internal/integration/...`.