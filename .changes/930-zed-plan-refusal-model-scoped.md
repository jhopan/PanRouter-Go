### Fixed
- **A provider plan refusal for one model no longer parks the whole account.**
  Zed Cloud answers an out-of-plan model with
  `403 Access to model "claude-sonnet-5-5" is not included in your plan`
  (measured live 2026-12-14). `isModelScopedError` did not recognise that
  phrasing, so `comboLockRetryable`/the fallback loop wrote an account cooldown
  beside the model lock — every other model the plan DOES serve then answered
  `502` for the cooldown window (`pinned connection ineligible … reason=account
  cooldown until …`), while **Test Connection** still went green because it only
  probes the account API and the catalogue, never a completion.
  `mentionsGate` (`internal/handlers/chat/fallback.go`) now treats
  `not included in your plan` as a model gate, so the refusal locks that model
  only.

### Verified
- `TestModelScopedError_NegativeAuthTestsPinAccountCooldown` (new case
  `403 zed plan refusal is model scoped`), `go test ./internal/handlers/chat/`,
  `go build ./...`.