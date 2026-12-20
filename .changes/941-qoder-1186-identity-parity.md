### Fixed
- **Qoder CLI 1.1.86 wire identity & queue correlation parity (`internal/proxy/executor`)**:
  - Updated `Cosy-Version` and `business.version` from `1.1.78` to `1.1.86` (matching local `qodercli 1.1.86`).
  - Added `Cosy-MachineCode` (matching `Cosy-MachineType`) to `buildQoderCosyHeaders` and `X-RequestSet-ID` / `X-Session-ID` correlation headers to chat requests via `qoderApplyChatHeaders`.
  - Switched `qoderFetchQueueStatus` from `proxy.DoRequest` to `proxy.SendCaseSensitive` so `Cosy-MachineId`/`Cosy-MachineCode` casing and exact `X-Request-ID`/`X-Session-ID` correlation headers are preserved on `/algo/api/v2/service/ask/queue/status` polls.
  - Verified live against `api2.qoder.sh`: `model/list` returns `200 OK` (18 models); inference currently returns `10605` (`queueType: "p4"`, `retryAfterSeconds: 60`) server-side even with `qodercli 1.1.86`'s own embedded WASM signer, confirming the queue is account/tier-side capacity throttling rather than a header/signing rejection.
  - Verified: `go test ./internal/proxy/executor/ ./internal/proxy/ ./internal/providers/ ./internal/handlers/chat/ -count=1`, `go build ./...`.
