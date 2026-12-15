### Added
- **`perch-cli` provider: Perch hosted models served through the local Perch CLI.**
  Reverse-engineered with REA (the shipped `perchai-cli@2.4.150` bundle) and a
  mitmproxy capture of `perch run --json`. The HTTP surface cannot be used
  directly: `POST /api/perch-terminal/model-call` answers `403
  perch_surface_required` ("Perch-hosted models for use in Perch AI Web,
  Desktop, and CLI only. Direct API access is not included.") unless the request
  carries a turn ticket and the CLI's own body shape, so the lane runs the CLI
  instead of impersonating it.
  - `internal/proxy/executor/perch_cli.go`: spawns
    `perch run --json --mode ask --model <tier> --cwd <tmp>`, feeds the
    conversation on stdin **as a file** (the CLI classifies fd 0 with fstat and
    reads only the "file" kind on Windows; a pipe aborts with "Prompt untuk perch
    run tidak ada"), and translates the `--json` document to OpenAI chat
    completions (stream and whole). Windows `.cmd` shims run through the command
    interpreter; `PERCH_CLI_BIN` overrides the binary.
  - Models map to Roost tiers: `standard`, `standard-1m`, `pro`, `pro-1m`
    (published as `perch-cli/*` and alias `perch/*`), with the tier windows
    recorded in `internal/providers/capabilities.go` (200K / 1M).
  - A failed turn exits non-zero **and** writes its reason to stdout, so the
    document is parsed first: `starter_model_blocked` / `not_authorized` map to
    403 (plan gate or a lost CLI session), `turn_rate_limited` to 429 with the
    CLI's own `Retry-After`, everything else to 502.
  - Registry: `provider_registry.go`, `providers.go` (`NoAuth`,
    `perch://cli/run`), `registry_models.go`, `registry_aliases.go`,
    `aliases.go` (`perch` → `perch-cli`), executor registration.

### Verified
- `go test ./internal/proxy/executor/ -run Perch`, `go test ./internal/providers/`,
  `go build ./...`.
- End to end on a local gateway (`:20219`, `PERCH_CLI_BIN` pointing at the npm
  shim): `POST /v1/chat/completions {"model":"perch/standard"}` →
  `200`, `content: "halo dari gateway"`, 13.9 s (one real CLI turn). A `pro`
  request on a Starter account → `403` with the plan reason. After a burst of
  probe turns the account's own turn path answered `not_authorized`; that is
  account rate limiting, not the lane (the same message appears from the CLI
  directly).

### Known limits
- `--mode ask` means no tool calling on this lane (the CLI's agentic mode is a
  different product surface), and each request spawns the CLI, so latency is
  seconds, not milliseconds.
- The gateway host must have `perchai-cli` installed and `perch login` completed;
  the lane uses the CLI's stored session, not a gateway credential.
- Perch's Starter tier serves Standard/Standard 1M only; Pro tiers require a Pro
  plan and are reported as a 403 plan refusal.
