### Fixed
- **Qoder identity parity with the official CLI (qodercli 1.1.78), plus the
  static model fallback the reference carries.**

The executor signed with `Cosy-Version: 1.0.0`, lower-cased header names
(`Cosy-Machineid`), `x86_64_windows`, `Cosy-Data-Policy: disagree`, and sent
device-token traffic to `api3`. The reference (and the CLI capture it ports)
uses `1.1.78`, the CLI's case-sensitive header names
(`Cosy-MachineId/MachineToken/MachineType/MachineOS/MachineHostname`), a stable
UMID-shaped machine token/type, `agree`, the scene/business headers,
`Login-Version: v2`, `User-Agent: Bun/1.4.2`, `traceparent`, and `api2.qoder.sh`
for every intl inference request. All of that is now built in
`buildQoderCosyHeaders`; `business.version` and the signed `cosyVersion` report
`1.1.78`, and the registry base URL plus the model-list endpoint point at api2.

- A request whose header spelling must survive the case-sensitive gateway now
  uses `proxy.SendCaseSensitive` (Qoder chat, model list, queue status), instead
  of `http.Header.Set` canonicalizing `Cosy-MachineId` into `Cosy-Machineid`.
- `qoderModelConfig` now falls back to the static `QODER_MODEL_MAP` minimal
  config (`max_input_tokens: 200000`, `max_output_tokens: 65536`) when the live
  catalog misses a key the CLI still serves (`dfmodel_v41`, `lite`, `jmodel`,
  `fast`, `*_latest`, …), instead of refusing locally with
  `model_config not yet known`.

Verification: `go test ./internal/proxy/executor/ ./internal/proxy/
./internal/providers/`, `go build ./...`.

Known limit: the VPS account still answers `10605 isQueued` (`queueType=p4`,
`retryAfterSeconds=60`) for every model, including plain `auto`, even with the
new identity and api2 — the upstream admission queue is server-side. qodercli
1.1.86 additionally signs inference with an embedded WASM signer
(`prepareInferRequest`) that this Go lane does not implement; a request without
it can still be treated as a non-official client.
