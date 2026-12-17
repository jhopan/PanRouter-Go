# PanRouter-Go — Team Engineering & AI Collaboration Guidelines

This repository (`PanRouter-Go`) is the high-performance, native Go implementation
of [**PanRouter**](https://github.com/jhopan/PanRouter). It started life as a
cleaned fork of [panrouter-go](https://github.com/jhopan/PanRouter-Go) by
Luqmanul Hakim, which is itself a Go port of
[9router](https://github.com/decolua/9router) by decolua and contributors. Both
are MIT and both keep their copyright notice in `LICENSE`.

---

## 0. Lineage, Credit & The One Rule

### Lineage

This repository began from a Go port of two MIT projects. **Both copyright
notices stay in `LICENSE` — never remove them.** They are the entire attribution,
and that is the only role they have here.

| Project | Author | Status |
|---|---|---|
| **[9router](https://github.com/decolua/9router)** | decolua and contributors | Licence credit only. The router this code ultimately descends from |
| **[9router-go](https://github.com/luqman-v1/9router-go)** | Luqmanul Hakim | Licence credit only. The Go port this repository started from; its git history was intentionally dropped |

**Neither is a reference any more, and neither is a sync source.** Do not port
changes from 9router-go, do not read it to decide what this repo should do, and do
not cite it as the specification for a behaviour. The single behaviour reference is
PanRouter — §1. Where an existing comment cites a 9router issue as the *origin* of
a behaviour, that comment is history: what the behaviour must match is PanRouter's
current code.

### The One Rule

> **PanRouter (Node) is the behaviour reference. This repo reproduces it.**

```
PanRouter (JS, Node)        <- source of truth: behaviour, headers, error handling
      |
      |  port the change, by hand
      v
PanRouter-Go (Go, binary)   <- reproduction: same behaviour, ~6x less RAM
```

- **A bug fixed in PanRouter is not fixed here** until it is ported, unless the
  operator asks for it here. The two code bases drift silently; assume nothing
  about the other side.
- **A provider that changed its wire format** is captured in PanRouter first —
  that is where the MITM capture and the live test live — then reproduced here.
  Where the reference and this repo disagree, this repo may carry the correct
  behaviour on the operator's instruction; see the next bullet.
- **PanRouter is the reference to READ; mirroring a change INTO it is the
  operator's call, not this repo's.** Read PanRouter first and treat what it
  does as the contract to match. But when the operator asks for a behaviour
  here, implement it here and record the divergence — do not hold the work
  hostage to a PanRouter commit, and do not open a PanRouter PR unprompted.
  Only port a change into PanRouter when the operator explicitly says so.
  (Operator directive, 2026-11-17.)
- **Never invent behaviour here.** If PanRouter does X and this repo does Y,
  that divergence is a bug in this repo when Y is worse and PanRouter is the
  intent — unless the divergence is deliberate and recorded (§7.6). The
  operator's instruction above decides when a fix lands in PanRouter; it does
  not decide whether this repo may hold a correct fix.
- **When porting, port the comment too.** PanRouter's comments explain *why* a
  header exists, why an error is classified a certain way, why a lock lasts a
  certain time. That reasoning is the valuable part; the code is the easy half.

---

## 1. Upstream Source of Truth & Local Reference

When implementing features, fixing bugs, adding providers, updating routing
logic, or verifying API parity, **PanRouter is the only reference.** Everything
this repository does is either PanRouter's behaviour or a documented divergence
from it; nothing here is justified by "9router did it".

| Role | Repository | Local path |
|---|---|---|
| **Behaviour reference (the only one)** | `https://github.com/jhopan/PanRouter` | `C:/Users/ACER/Documents/Project/Panrouter` |
| Licence credit, not a reference | `https://github.com/luqman-v1/9router-go` (and `decolua/9router` above it) | — |

### Parity Protocol

1. **Inspect PanRouter first.** Before writing or modifying logic, read the
   corresponding file in the PanRouter clone. Its `tests/unit/` holds the
   regression cases that encode *why* each behaviour exists. Reading it is
   mandatory; mirroring a fix into it is not (§0).
2. **Behavioural compatibility (100% contract match)**:
   - `/v1/*` request/response schemas (Chat Completions, Messages, Embeddings,
     Audio, Models).
   - Dashboard `/api/*` endpoints (Connections, Combos, ProxyPools, Settings,
     ProviderNodes, Usage, Auth).
   - Combo expansion, model fallback, account rotation, strike-breaker quota.
   - SQLite database compatibility (`~/.panrouter/db/data.sqlite`).
3. **Changelog tracking.** When porting, reference the PanRouter commit, file and
   line in your `.changes/<pr-number>-<slug>.md` fragment. Never write it into
   `CHANGELOG.md` — see §7.6 for the rule and the reason.

### Drift that had to be ported first — all five are ported

These were fixed in PanRouter and **not yet** here, and they are why accounts were
being banned, so they outranked any feature work. All five are ported now. The
reasoning stays beside each one: it is what a future change must not undo.

**1. CodeBuddy CLI identity is 2.178.0, one constant for both lanes.**
`providers.CodeBuddyCLIVersion` (`internal/providers/codebuddy_identity.go`) is
the single source of truth; the executor sends `Accept: application/json`,
`Content-Encoding: gzip` over a gzipped body, `X-User-Id` from the token's `sub`
claim, Stainless SDK `7.39.0`, Node `v26.7.0`, `X-Agent-Type: main` /
`X-Agent-Runtime: other`, and **no** `X-App`, `X-Product-Version` or
`X-Stainless-Helper-Method` — the official CLI never sends those, and sending them
is itself a signal. Pinned by `internal/proxy/executor/codebuddy_cli_identity_test.go`.

**2. A rate limit stops the rotation; it does not walk the pool.**
A 429 on CodeBuddy Intl gets **zero retries**, the account is locked until the
provider's own reset **plus ten minutes**, and the rotation **stops**
(`stopsRotationOnRateLimit`, `internal/handlers/chat/fallback.go`); every other
provider keeps the pool walk. 29 requests in two seconds across 29 accounts is the
automation signature that produced `11140 request illegal` and 30-day bans.
Pinned by `TestHandleAccountFallback_CodeBuddyRateLimitStopsRotation`, which
asserts exactly one upstream attempt.

**3. The reset timestamp carries its own offset, plus a margin.**
`"your usage will reset at 2026-11-02 10:05:00 UTC+8"` becomes a lock until
`10:15 WITA`. The offset comes from the body — the server runs WIB (UTC+7), the
account is on WITA (UTC+8), and 10:05 UTC+8 is 02:05 UTC either way. Building the
epoch from the server's local zone shifts the lock by an hour, so the parser reads
the body's `UTC±N` and never `time.Local`. The ten-minute margin exists because
the request in flight, the clock skew, and the moment the counter rolls over are
not the same instant. Pinned by `TestCodeBuddyResetInstant_HonoursTheBodyOffset`,
which runs the same body under WIB, WITA and UTC and expects one instant.

**4. Stream watchdog: two budgets, not one.** The **first-chunk** budget (slow
prefill on a 120k-token context) is separate from the **inter-chunk** budget
(silence once tokens flow); one budget for both aborted healthy MiniMax turns.
MiniMax carries `stallTimeoutMs: 15m` and `firstChunkTimeoutMs: 10m`. The abort
message names the phase and carries the numbers, and the error carries
`code: "STREAM_STALL"` (`internal/proxy/stall_config.go`, `sse_error.go`). Pinned
by `TestStallReaderUsesTheBudgetForItsPhase` and
`TestStreamStallPayloadNamesPhase`.

**5. Auto-ping is off unless switched on.** `CODEBUDDY_AUTOPING_ENABLED` must be
exactly `"1"`, and the scheduler is not even started otherwise
(`internal/schedule/codebuddyautoping.go`) — the daily chat burst is what got the
accounts flagged. When it is on: one ping per connection per daily cycle keyed to
07:00 WIB, a deterministic slot per connection, a failure cooldown, and the
immediate first tick upstream sets on start and on a settings change. Pinned by
`TestCodeBuddyAutoPingMasterSwitch`, `TestCodeBuddyAutoPingImmediateFirstTick`,
`TestCodeBuddyCycleBoundaryIsWIBMidnight`.

### Secondary reference: OmniRoute

Some feature issues here are **port requests sourced from OmniRoute**, cited by a
file path in that repo.

- **Reference Repository**: `https://github.com/diegosouzapw/OmniRoute` —
  TypeScript/Next.js, MIT, a *sibling* gateway (not this repo's upstream). It
  vendors its own `open-sse/` tree under the `@omniroute/open-sse` alias, so its
  layout is recognizable but **not** the same as ours.
- **When an issue cites OmniRoute**, treat the cited file as the *feature
  specification*. Do not guess its contents and do not port from memory.

**OmniRoute Porting Protocol**

1. **Fetch the cited file first**, from raw:
   `https://raw.githubusercontent.com/diegosouzapw/OmniRoute/main/<path>`. Fetch
   the related UI component too — the port must match dashboard *behaviour*, not
   just the API shape.
2. **Port the contract, not the code**: endpoints, payloads, status codes,
   filter/sort rules. Never transliterate TypeScript into Go (see §4.A).
3. **Map by responsibility** — OmniRoute `src/lib/usage/*.ts` →
   `internal/handlers/dashboard/` + `web/src/api/client.ts`;
   `open-sse/executors/` → `internal/proxy/executor/`; `src/app/` components →
   `web/src/`.
4. **OmniRoute is secondary.** Where it conflicts with PanRouter, §0 and §1 win;
   record the deliberate divergence in your `.changes/` fragment (§7.6).

### What NOT to port

| PanRouter feature | Status | Why |
|---|---|---|
| MITM interception (`src/mitm/**`, ~15 files) | **not ported** | Not used in this deployment. `internal/mitm/` exists but is **unwired** — nothing imports it; it arrived with the ancestor sync and carries no Go port of the upstream behaviour. Treat it as dead weight until someone wires it deliberately. |
| Tunnel (Cloudflare / Tailscale) (`src/lib/tunnel/**`, `src/app/api/tunnel/**`) | **ported** | `internal/tunnel/` (manager, cloudflared, tailscale, healthcheck, pid) + `/api/tunnel/*` dashboard routes + `tunnel_test.go`. This row used to say "not ported"; the code is here and wired. |
| Next.js dashboard (`src/app/(dashboard)/dashboard/**`) | replaced | The embedded Svelte 5 app in `web/src` is the dashboard. |
| `better-sqlite3` (`src/lib/db/**`) | replaced | `internal/db` on `modernc.org/sqlite` (pure Go, CGO-free). |
| `src/lib/pxpipe/**` (4 files: install/loader/service/events) | **not portable** | It `npm install`s a package and `require()`s it in-process to transform requests. A single static Go binary has no npm and no `require`; the Go-native equivalent is `internal/tokensaver` (RTK/Caveman/Ponytail) plus `internal/headroom`. The `/api/pxpipe/*` status/install routes are therefore absent by design, not by omission. |
| MCP stdio/SSE bridge (`src/app/api/mcp/**`, `src/lib/mcp/**`) | **ported** | `internal/mcpbridge` (plugin table, one child per plugin, session UUIDs, smart text filter) + `/api/mcp/{plugin}/{sse,message}` in `internal/handlers/dashboard/mcp.go`; children are killed on server stop. A plugin whose server is itself a Node package runs as a child process — the bridge does not embed Node. |

---

## 2. Architecture & Codebase Mapping

| Upstream Path (`C:/Users/ACER/Documents/Project/Panrouter`) | PanRouter-Go Path | Description & Role |
| :--- | :--- | :--- |
| `open-sse/translator/` | `internal/translator/` | Protocol format converters (OpenAI ↔ Claude Messages ↔ Gemini ↔ Antigravity). |
| `open-sse/executors/` | `internal/proxy/executor/`, `internal/proxy/` | Upstream provider callers, SSE stream adapters, tool ID repair, cloaking. |
| `open-sse/providers/registry/`, `open-sse/config/providerModels.js` | `internal/providers/` | Provider definitions (120+), model catalogs (`registry_models.go`), aliases (`aliases.go`), OAuth (`oauth.go`). |
| `open-sse/handlers/chatCore.js`, `src/sse/handlers/chat.js` | `internal/handlers/chat/` | Chat routing, combo fallback, fusion, resolution, quota handling. |
| `open-sse/rtk/` | `internal/tokensaver/` | Prompt token compression (RTK), Caveman, and Ponytail system prompts. |
| `src/app/api/` (Next.js API routes) | `internal/handlers/dashboard/`, `internal/handlers/` | Dashboard REST & SSE APIs (connections, combos, proxypools, usage, settings). |
| `src/lib/db/` | `internal/db/` | SQLite database layer (using pure-Go `modernc.org/sqlite`). |
| `src/app/` (Next.js React 19 Frontend) | `web/src/` | Dashboard UI: Built with **Svelte 5 + Vite 8**, embedded into the binary via `web/embed.go`. |
| `cli/` (npm launcher package) | `cmd/panrouter-go/main.go` | Single-binary CLI launcher and runtime daemon. |
| `tests/` (Vitest suites) | `*_test.go` | Go unit and integration test suites. |

---

## 3. Provider Independence & Anti-Hardcoding Principles (STRICTLY MANDATORY)

Every upstream provider in this repository (`antigravity`, `opencode`, `claude`, `codex`, `cline`, `freebuff`, `xai`, `gemini-cli`, `qoder`, etc.) is **strictly distinct, independent, and isolated**. You **MUST NEVER** merge, conflate, cross-alias, or hijack one provider into another.

### A. Strict Provider Isolation (No Cross-Hijacking)
1. **Never Confuse or Conflate Providers**:
   - `antigravity` is **NOT** `opencode`. They have completely separate upstream APIs, different authentication mechanisms (Google Cloud Code OAuth tokens vs OpenCode public tokens), and separate model catalogs.
   - A request targeted at `ag/<model>` or `antigravity/<model>` must **always and only** be routed to the Antigravity executor.
   - An OpenCode model (e.g. `space-bunny-free`, `muse-spark-*`, `big-pickle`, `*-free`) belongs exclusively to `opencode` (`oc/`). It must **never** be injected into, aliased to, or redirected from Antigravity.
2. **Zero Cross-Provider Aliasing**:
   - `ResolveProviderProxyPoolID` and connection lookups must only check genuine aliases (e.g. `ag` ↔ `antigravity`, `oc` ↔ `opencode`, `cline` ↔ `clinepass`). Never fall through from `antigravity` to `opencode` or vice versa.

### B. Ban on Hardcoded Model Rewrites
- **No Substring-Based Provider Switching**:
  - ❌ `if (provider == "antigravity" || provider == "ag") && strings.Contains(model, "muse-spark") { provider = "opencode" }` (Strictly forbidden).
  - ❌ `if isOpenCodeModel(model) { provider = "opencode" }` (Strictly forbidden).
- **Uniform Provider Handling**:
  - Every provider must handle all of its models uniformly ("seluruh provider disamakan").
  - Routing decisions must be driven by explicit catalog registration, model aliases in the database, custom provider node prefixes, or standard `provider/model` wire syntax—**never by ad-hoc string inspections**.

### C. General vs Custom Abstractions
- **Shared / General Abstractions**:
  - If a mechanism is general across providers (e.g. streaming SSE adapters, HTTP retry with direct fallback on proxy errors, token estimation, client session resolution), encapsulate it into an agnostic, generally named package or helper:
    - ✅ `proxy.NewFallbackTransport(...)`
    - ✅ `proxy.ForwardOpenAI(...)`
    - ✅ `handlerutil.ExtractSessionID(r)`
    - ✅ `translator.ConcealFingerprintTools(...)`
- **Provider-Specific Custom Logic**:
  - If a provider has unique protocol requirements, custom headers, or quirky payload envelopes, build a dedicated, self-contained executor or handler file:
    - ✅ `internal/translator/antigravity.go` (Google Cloud Code assist envelope)
    - ✅ `internal/proxy/executor/freebuff.go` (Freebuff multi-session & client_id cloaking)
    - ✅ `internal/proxy/executor/opencode.go` (OpenCode fingerprinting & Responses API transformation)
    - ✅ `internal/handlers/media/antigravity_image.go` (Antigravity image generation)
  - **Rule**: Provider-specific custom logic must stay strictly within that provider's execution path. It must **never** leak into generic routing, sibling provider paths, or universal middleware.

### D. Dashboard & UI Parity Discipline
- **Respect Registry Flags (`modelsFetcher`)**:
  - The "Suggested free models" UI section must strictly depend on the provider's `modelsFetcher` declared in the catalog.
  - Never add artificial `else if (providerId === '...')` blocks in `ProviderDetailView.svelte` to inject models from one provider into another.
  - Buttons like `Import from /models` must only appear for providers that genuinely support dynamic catalog discovery upstream (`cline`, `clinepass`, `qoder`, `qoder-cn`).

---

## 4. Golang Engineering & Optimization Principles
> **CORE MANDATE: Do NOT blindly transliterate JavaScript / TypeScript into Go!**  
> While the observable external behavior and API contract must match upstream 100%, the internal Go implementation must leverage Go's performance, strong typing, low memory footprint, and idiomatic concurrency.

### A. Performance & Zero-Allocation Streaming
- **Stream, Don't Buffer**:
  - Upstream JS often buffers entire response bodies or converts buffers to strings. In Go, stream SSE chunks directly using `io.Reader`, `io.Writer`, `bufio.Reader`, or `bufio.Scanner`.
  - Avoid buffering whole LLM streaming responses in memory unless modification/repair is strictly required.
- **Minimize Memory Allocations**:
  - Reuse byte slices and buffers with `bytes.Buffer` or `sync.Pool` in hot proxy forwarding paths.
  - Avoid unnecessary `[]byte(str)` and `string(bytes)` conversions in hot loops.
  - Use `json.RawMessage` to forward opaque/passthrough payload segments without unmarshaling into generic intermediate `map[string]any`.
- **HTTP Transport Hygiene**:
  - Reuse `*http.Client` instances with pooled `http.Transport` (`MaxIdleConnsPerHost`, keep-alives enabled, appropriate response header timeouts). Never instantiate an unconfigured `&http.Client{}` per request.
- **SQLite Access: One Read Per Page, Never N+1 (STRICTLY MANDATORY)**:
  - Never issue a query per row inside a loop over query results. A list endpoint that reads related data per row pays 1 + N statements and one ledger pass per row; on the §4.G hardware that pattern measured ~700 ms for one dashboard list (GET /api/keys on a 108k-row ledger, fixed 2026-10-29).
  - Batch the read: one statement over the whole page with an `IN (...)` list or a `VALUES` CTE. In-repo patterns to copy: `GetAllowedModelsForKeys` (`internal/db/modelaccess.go`), `GetPlansForKeys` (`internal/db/plans.go`), `GetApiKeyTokenUsageForKeys` (`internal/db/quota_reset.go`).
  - The batched statement must be answered from an index, not a scan. Run `EXPLAIN QUERY PLAN` before merging; any `SCAN <table>` on a large table means stop and reshape or add the index. Covering composites beat bare equality indexes when the statement aggregates columns (see the `idx_uh_apikey_tok` / `idx_uh_clientkey_tok` pair and `supersededIndexes` in `internal/db/schema.go`).
  - Pin the plan with a unit test so a later schema edit cannot silently reintroduce the scan (patterns: `TestGetApiKeyTokenUsageForKeysQueryPlan`, `TestUsageHistoryClientKeyIndexExists`).
  - Hoist correlated scalar subqueries out of per-row predicates: SQLite re-evaluates them for every candidate row, which cost 2.5x the whole per-key path on that same ledger. Read such a value once per page and pass it as a CTE column or bound parameter instead.

### B. Concurrency & Goroutine Safety
- **Context Propagation**:
  - Always accept and propagate `context.Context` down to database queries, HTTP requests, and background workers. Respect client disconnections (`r.Context()`) immediately to abort in-flight upstream LLM calls.
- **Prevent Goroutine Leaks**:
  - Every spawned goroutine must have a deterministic lifecycle tied to a context or channel exit condition.
- **Concurrency Control & Synchronization**:
  - Guard mutable shared state (token caches, strike counters, rate limiters, proxy pools) using unexported `sync.RWMutex` / `sync.Mutex` followed immediately by `defer mu.Unlock()`.
  - Never concurrently read/write Go maps without mutex protection.
  - Use `golang.org/x/sync/singleflight` to collapse duplicate concurrent requests for identical external resources (e.g. OAuth token refresh, remote catalog sync).

### C. Type Safety vs Dynamic JSON
- **Strong Typing Over `map[string]any`**:
  - Use strongly typed structs for known wire protocols (OpenAI Chat Completions, Anthropic Messages, Gemini GenerateContent, Antigravity envelopes).
  - Use unexported fields or typed wrappers instead of passing untyped maps across package boundaries.
  - Reserve `any` / `map[string]any` strictly for dynamic, provider-specific, or open-ended passthrough payloads.
- **Enumerations for closed value sets**: Represent finite, known-at-build-time choices with named enum-like types and constants instead of repeating raw string literals in logic, comparisons, switches, or serialized state. In Go, define a named type with constants; in TypeScript, prefer a string-literal union (or an `enum` when runtime enumeration is needed). Reuse the canonical definition across callers.
- **Do not force enums onto open-ended values**: Keep strings for user input, provider/model IDs, URLs, paths, arbitrary JSON keys, protocol values that must remain extensible, and exact wire-format literals where a named constant alone is appropriate. Preserve required JSON/API wire values when introducing typed enums.
- **No duplicated string checks for closed sets**: If a string represents a finite internal mode, status, kind, or category, compare against the named constants/type rather than embedding its literal at each use site. Validate external input against the canonical set at the boundary.
- **Clean JSON Serialization**:
  - Use accurate struct tags (`json:"fieldName,omitempty"`). Omit zero-value fields when required by upstream provider specs.

### D. Code Style, Modularity & Cognitive Complexity
- **Cognitive Complexity**: Maintain SonarQube cognitive complexity $\le 15$ per function/method.
- **Guard Clauses**: Keep the happy path left-aligned using early returns. Avoid nested `if/else` ladders (3+ levels forbidden). Decompose branching into focused private helper functions.
- **File Size Discipline**: Target files $\le 300$ LoC (modularize files $>400$ LoC into focused files or subpackages).
- **Dependency Injection**: Use Uber Fx (`go.uber.org/fx`) in `internal/app/` for clean wiring. Usecases and handlers must never perform defensive `nil` checks on injected dependencies—fail fast during startup container initialization.
- **Functional Helpers**: Prefer [`github.com/samber/lo`](https://github.com/samber/lo) (`lo.Map`, `lo.Filter`, `lo.Contains`, `lo.Ternary`, `lo.ToPtr`) for clean slice operations instead of handwritten boilerplate loops.

### E. Error Handling
- **Wrap Errors with `%w`**: Always provide caller context: `fmt.Errorf("receiver.MethodName: %w", err)` or `fmt.Errorf("op: %w", err)`.
- **Error Inspection**: Use `errors.Is(err, target)` for sentinels and `errors.As(err, &target)` for custom types. Never rely on `strings.Contains(err.Error(), ...)`.
- **Zero Panic Policy**: No `panic()` in handlers, services, or proxy execution. Recover gracefully and emit appropriate HTTP/SSE error payloads.

### F. Dependencies & Portability

The build ships one binary per target from pure Go source. That guarantee is the
only thing that constrains a dependency here — not its size, and not how heavy it
looks. A large pure-Go library is fine; a small one that needs cgo is not.

- **A new dependency is allowed. Do not refuse one on the grounds that it looks heavy.** Judge it by the two conditions below, not by its import graph or download size. Opaque or heavyweight is a reason to measure the cost and say so; it is not a reason to declare the approach impossible.
- **The two conditions are mandatory and both are cheap to check. Run them before proposing the dependency, not after:**
  1. **Portability.** Every pair in `CROSS_TARGETS` still builds with cgo disabled. Read the list from the `Makefile` rather than restating it, so a target added there cannot be forgotten here:
     ```bash
     for pair in $(grep -E '^CROSS_TARGETS *:=' Makefile | sed 's/.*:=[[:space:]]*//'); do
       CGO_ENABLED=0 GOOS=${pair%-*} GOARCH=${pair#*-} \
         go build -o /dev/null ./cmd/panrouter-go/ || echo "FAIL $pair"
     done
     ```
     This needs `web/dist` to exist first (`make web-build`), because `web/embed.go` is a `//go:embed all:dist` directive — a fresh clone fails here for that reason and not for portability. `make cross` runs the same loop but also invokes `web-build`, so it needs Bun; the raw loop is the cheap check for a Go-only change.
  2. **A coherent module graph.** `go mod tidy` leaves `go.mod` unchanged, and a module the repository actually imports is listed as a **direct** require rather than `// indirect`.
- **Never claim a library cannot be used without building it.** A statement about *build* behaviour costs one command to verify, so verify it. An unverified "this is impossible here" is the expensive mistake: it discards a working approach, and the redesign that follows is paid for by everyone who later has to work around its absence.
- **State the cost you measured rather than the cost you assumed.** When an approach has a heavier and a lighter variant, name both and their measured difference — binary size, module count, or both — so the choice is made on a number. Prefer the lighter variant when it meets the requirement; take the heavier one when the requirement genuinely needs what it adds, and say which requirement that is.
- **Forbidden regardless of size:**
  - Any library requiring cgo. It ends the `CGO_ENABLED=0` guarantee for every target at once.
  - Build tags or platform-specific files that break any target in `CROSS_TARGETS`. These turn a single portable binary into a per-platform build, which is the one property this pipeline exists to keep.


### G. Deployment Target: Small Hardware

The gateway is expected to serve from a **1 vCPU box with a small memory ceiling** — an operator's router, a Raspberry Pi, or the cheapest VPS they own. That is why §4.A–§4.F read the way they do: stream instead of buffering, bound every cache and goroutine, reuse the pooled `http.Client`. Code can be correct and still be a regression here.

- **A change that measurably raises steady RSS or per-request CPU on that box is a regression**, even when every test passes and the wire contract is unchanged. Measure the real binary on a real request path before and after, and put the number in the PR.
- **Bound everything that grows.** A cache needs a size or a TTL, per-connection state needs a lifetime, and a goroutine per request needs a reason to exist. An unbounded map keyed by a client-supplied value is a memory leak with a schedule.
- **Take the smaller mechanism when both meet the requirement** — a slice over a map, a counter over a histogram, `json.RawMessage` over `map[string]any` on a hot path. When the heavier one is genuinely needed, say which requirement needs it.

---

## 5. Idiomatic Go Unit Testing Convention (`testing.T`)

All unit tests in this repository **MUST** use Go's standard library `testing` package (`testing.T`). Do **NOT** introduce heavy external BDD test frameworks (such as Ginkgo/Gomega or testify suite) to keep `go.mod` clean, compilation fast, and the test suite unified across all packages.

This rule is about test *style*, not about dependencies in general: it forbids adopting a BDD framework as the way tests are written, and says nothing against a new runtime dependency that satisfies §4.F. The two sections do not conflict — §4.F governs what may enter `go.mod`, this one governs how tests are shaped once it has.

### A. Table-Driven Tests Pattern
For functions with multiple inputs, edge cases, or status transformations, always structure tests using table-driven tests:

```go
func TestResolveModelAlias(t *testing.T) {
	tests := []struct {
		name     string
		input    string
		expected string
		wantErr  bool
	}{
		{
			name:     "resolves known alias",
			input:    "cbcn",
			expected: "codebuddy-cn",
			wantErr:  false,
		},
		{
			name:     "canonical id passes through",
			input:    "openai",
			expected: "openai",
			wantErr:  false,
		},
		{
			name:     "unknown alias returns error",
			input:    "unknown-xyz",
			expected: "",
			wantErr:  true,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got, err := ResolveModelAlias(tt.input)
			if (err != nil) != tt.wantErr {
				t.Fatalf("ResolveModelAlias() error = %v, wantErr %v", err, tt.wantErr)
			}
			if got != tt.expected {
				t.Errorf("ResolveModelAlias() = %q, want %q", got, tt.expected)
			}
		})
	}
}
```

### B. HTTP Handler Testing (`httptest`)
Use `net/http/httptest` (`httptest.NewRecorder()`, `httptest.NewRequest()`, and `httptest.NewServer()`) for testing endpoints, SSE streams, middleware, and reverse proxy forwarding:
- Verify HTTP response status codes: `if rec.Code != http.StatusOK { t.Fatalf(...) }`.
- Verify response headers (e.g. `Content-Type: text/event-stream`).
- Inspect response body or unmarshal JSON into typed structs rather than `map[string]any`.

### C. Testing Best Practices
1. **Meaningful Subtest Names**: Use clear `t.Run("describes behavior/condition", ...)` naming.
2. **Fail Fast vs Accumulate**:
   - Use `t.Fatalf()` when a failure invalidates subsequent checks (e.g. nil pointer, unexpected error, failed setup).
   - Use `t.Errorf()` when verifying independent fields of a struct.
3. **No External Network Dependencies in Unit Tests**:
   - Use `httptest.NewServer` or mock clients to simulate upstream LLM providers and OAuth endpoints.
   - Tag live/upstream-dependent network tests clearly (e.g. `live_e2e_test.go` or guard with env checks) so that standard unit tests pass completely offline.
4. **Deterministic & Isolated**:
   - Tests must clean up temporary database files or use in-memory SQLite (`:memory:`) where applicable.

### D. Feature Integration Tests (`internal/integration`, `integration` build tag)

Unit tests call handlers directly or mount a hand-built router, so they cannot see a regression in the wiring production actually uses. The suite in `internal/integration/` closes that gap: it boots `app.ProvideRouter` (the real middleware stack and route table) on a real HTTP listener against a temporary SQLite database, with every provider call intercepted by a fake `httptest` upstream seeded through `providerConnections.data.baseUrl`. `internal/integration/bootfx/` boots the full fx graph — `DatabaseModule` and `ServerModule` included — once, in its own test binary.

1. **Run them with `make test-integration`** (or `go test -tags=integration ./internal/integration/...`). The tag keeps `go test ./...` fast; the CI `integration` job runs the suite on every PR, so a regression in routing, auth, account rotation, or usage accounting fails on the PR that introduces it instead of on a user's next request.
2. **Use the harness helpers, never raw setup.** `newProviderEnv(t)` is the common fixture: an `Env` with one DeepSeek connection aimed at a fake upstream. `newEnv(t)` is the bare gateway. Both open the database, apply the real schema bootstrap, and seed a client API key; `newEnv` also pins the token savers off so upstream payloads stay comparable byte for byte. Add connections with `env.AddConnection(t, ...)` and combos with `env.AddCombo(t, ...)`.
3. **Every helper takes the running test as its first argument.** `Env` holds no `*testing.T`: capturing the parent would make a failing `t.Run` call `FailNow` on the parent from the subtest's goroutine, which the `testing` package reports as "subtest may have called FailNow on a parent test" and attributes to the wrong line.
4. **Never let a test reach the network.** A provider must be an `env.NewUpstream(t, ...)` fake, and the fake must assert what the gateway sent (`upstream.Last(t).Model(t)`, `.Header`). `AddConnection` reads the stored row back and fails when the fake URL did not persist, because an empty `data.baseUrl` falls through to the real provider URL from `providers.KnownProviders`. No real provider credential may be required for the suite to pass.
5. **Do not boot `app.DatabaseModule` outside `bootfx/`, and boot it only once there.** `db.InitGlobalDatabase` is a process-wide `sync.Once` and `fxApp.Stop()` closes that handle for good, so a second boot in the same binary would reuse a closed database and an already-cancelled shutdown context.
6. **Assert observable behaviour, not wiring.** A useful case pins a contract a client depends on (the status a client sees, the model the provider receives, the row written to `usageHistory`). Testing that a route exists, or that a handler forwards to itself, proves nothing. When a subtest looks for one row in a listed collection, select it by id and fail when it is absent — a loop that only errors on a match passes vacuously when the list comes back empty.

---

## 6. Frontend Engineering & Svelte 5 Standards (`web/`)

The dashboard UI in `web/` is built with **Svelte 5 + Vite 8 + TypeScript + Tailwind CSS**, compiled to `web/dist`, and embedded directly into the Go binary via `embed.go` (`//go:embed all:dist`).

> **Upstream Parity Notice**: While upstream `panrouter` uses Next.js 16 and React 19 (`useState`, `useEffect`, JSX), `panrouter-go` uses **Svelte 5**. All UI features, views, and modals from upstream must be ported to idiomatic Svelte 5.

### A. Svelte 5 Runes (STRICTLY MANDATORY)
Always write modern Svelte 5 code using Runes. **Never use legacy Svelte 3/4 syntax.**

1. **Component Props (`$props`)**:
   - Define an explicit TypeScript `interface Props { ... }` or inline type.
   - Use `$props()` to destructure with defaults:
     ```svelte
     <script lang="ts">
       interface Props {
         title: string
         isOpen?: boolean
         count?: number
         onClose?: () => void
       }

       let {
         title,
         isOpen = false,
         count = 0,
         onClose = () => {},
       }: Props = $props()
     </script>
     ```
   - Use `$bindable()` for two-way bound props: `let { activeTab = $bindable('endpoint') } = $props()`.
   - ❌ **Forbidden**: `export let title = ''` (legacy Svelte 3/4 syntax).

2. **Reactivity (`$state`, `$derived`, `$effect`)**:
   - **State**: Use `$state(initialValue)` for local reactive variables: `let loading = $state(false)`.
   - **Derived Values**: Use `$derived(expression)` instead of legacy `$:` labels:
     ```svelte
     let filteredItems = $derived(
       items.filter(i => i.name.toLowerCase().includes(search.toLowerCase()))
     )
     ```
   - **Side Effects**: Use `$effect(() => { ... })` instead of legacy `$:` reactive statements:
     ```svelte
     $effect(() => {
       if (isOpen) {
         loadData()
       }
     })
     ```

3. **Snippets over Slots (`Snippet` & `{@render}`)**:
   - Use Svelte 5 snippets for slot content:
     ```svelte
     <script lang="ts">
       import type { Snippet } from 'svelte'
       let { children, footer }: { children?: Snippet; footer?: Snippet } = $props()
     </script>

     <div class="content">{@render children?.()}</div>
     {#if footer}<div class="footer">{@render footer()}</div>{/if}
     ```
   - ❌ **Forbidden**: `<slot />` or `<slot name="footer" />`.

4. **Modern Event Handlers**:
   - Use lowercase HTML event attributes: `onclick={handleClick}`, `onkeydown={handleKeyDown}`, `onchange={handleChange}`.
   - ❌ **Forbidden**: `on:click={handleClick}` (legacy Svelte 3/4 syntax).

---

### B. Upstream React 19 $\rightarrow$ Svelte 5 Porting Matrix

| Upstream Next.js / React 19 | panrouter-go Svelte 5 Equivalent |
| :--- | :--- |
| `useState(initial)` | `let val = $state(initial)` |
| `useMemo(() => compute(x), [x])` | `let computed = $derived(compute(x))` |
| `useEffect(() => { ... }, [deps])` | `$effect(() => { ... })` |
| `const ref = useRef(null)` | `let el = $state<HTMLElement \| null>(null); <div bind:this={el}>` |
| `{condition && <Component />}` | `{#if condition}<Component />{/if}` |
| `{items.map(item => <Row key={item.id} />)}` | `{#each items as item (item.id)}<Row {item} />{/each}` (always key with `(item.id)`) |
| `value={val} onChange={e => setVal(e.target.value)}` | `bind:value={val}` |
| `props.children` | `{@render children?.()}` |

---

### C. Design Tokens & Styling (Tailwind CSS)

Always use the established design tokens defined in `web/src/index.css` for consistent appearance across light and dark themes:

- **Brand (Terracotta)**: `bg-brand-500`, `text-brand-500`, `bg-primary`, `text-primary`, `hover:bg-primary-hover` (`#e56a4a`).
- **Surfaces**: `bg-surface`, `bg-surface-2`, `bg-surface-3`, `bg-sidebar`.
- **Borders**: `border-border`, `border-border-subtle`.
- **Text**: `text-text-main`, `text-text-muted`, `text-text-subtle`.
- **Radii**: `rounded-[10px]`, `rounded-[14px]`, `rounded-2xl`.
- **Shadows**: `shadow-[var(--shadow-warm)]`, `shadow-[var(--shadow-elev)]`.
- **Icons**:
  - Google Material Symbols: `<span class="material-symbols-outlined text-[18px]">icon_name</span>`
  - Lucide Svelte: `import { IconName } from 'lucide-svelte'; <IconName size={18} />`

---

### D. API Integration & Routing

1. **Centralized API Client**:
   - All HTTP requests to backend endpoints must go through `web/src/api/client.ts` (`api.getConnections()`, `api.getCombos()`, `api.getSystemVersion()`, etc.).
   - Define strongly typed TypeScript interfaces in `client.ts` or view-specific `types.ts`.
2. **Single Page Routing**:
   - Navigation tabs are managed via `web/src/lib/router.ts` (`ActiveTab` and `TAB_ROUTES`).
   - Modal dialogs should handle `Escape` key and click-outside backdrop dismissals.


### E. Svelte Type-Checking (`make vet-svelte`)

`tsconfig.app.json` includes `src`, but **`tsc` cannot parse `.svelte` files at all** — every Svelte `<script lang="ts">` block in this repo went untyped. The consequence is concrete: `bun run build`, `oxlint`, and `vite build` all report success for a component that calls a function it never imported, and the failure only appears when the code runs — a `ReferenceError` in the browser, after the button was clicked. That shipped in `QuotaTrackerView.svelte:300` (commit `3525284c` renamed the mint to `newResetCreditIdempotencyKey` and updated only the import) and was found by a user, not by CI.

`svelte-check` closes the hole but reports ~92 pre-existing type errors, so it runs as a **ratchet** (`web/scripts/svelte-check-ratchet.ts`) rather than a hard gate:

1. **Unresolved identifiers fail the build outright** — `Cannot find name`, `Cannot find module`, missing exports. These are the fatal class: each one is a `ReferenceError` waiting for a user click, and unlike a stylistic type mismatch they take a whole feature down.
2. **Total error count is pinned** in `web/scripts/svelte-check-baseline.json` and may only shrink. Every new type error fails the build.

Run it on any frontend change. When the count legitimately drops:

```bash
cd web && bun run ratchet:svelte -- --update
```

Never widen the baseline to make a failure disappear — fix the error, or split the PR and land the debt reduction on its own. The `--tsconfig tsconfig.app.json` flag is mandatory: the default resolves `tsconfig.json`, which has `files: []`, and silently checks **zero** components.


### F. Client Weight Budget

The dashboard is embedded in the binary and served by the same small box, usually to a phone. Weight is a review criterion here, not a matter of taste. Note the axis: §4.F governs what may enter `go.mod`, this governs what ships to the browser.

Measured on `main` + the first-paint work, 2026-10-21 (`cd web && bun run build`, then `du -sh dist`):

- `dist/` total: **4.6 MB**
- JS bundle: 1.2 MB raw / **232 KB brotli** · CSS: 115 KB raw / **15 KB brotli** · Material Symbols woff2: **349 KB** · `dist/providers` artwork: 2.2 MB (only the views that render it)
- The `.br`/`.gz` siblings are pre-compressed build output, not extra weight on the wire — see §6.G

- **Report the numbers for a UI change**: `bun run build`, then `du -sh dist` and the largest files. A few percent of drift is noise; a larger jump needs a reason in the PR.
- **A new runtime dependency has to pay for itself.** Icon packs, chart libraries, date/utility bundles and animation frameworks are the usual offenders. State what it buys and what it adds.
- **Costs that never appear in the bundle still count on this box**: an animation or transition on a list that can hold hundreds of rows, a poll faster than the data changes, an unbounded client-side array, one DOM node per data point, `backdrop-filter` or a large blur inside a scrolling container, and per-frame JS on a view that stays open.
- **A visual addition that costs measurably more than it gives may be refused, with the measured reason attached** — name the asset or the per-frame cost, and what the user gets from it. The build output is the measurement; "it is only a small card" is not.


### G. First-Paint Budget: Origin, Fonts, Compression

§6.F is about what the bundle weighs. This is about what the browser has to do to *show* it, and it exists because a dashboard that took 21 seconds to appear on a first visit was shipped and nobody measured it.

The symptom is the `Connecting to panrouter-go Localhost Gateway (:20130)...` screen hanging on the first dashboard open. **Before blaming the gateway, measure the client side.** The backend is almost never the cause: every boot endpoint answers in under 5 ms. The delay is in the bytes and round trips before the app mounts.

#### G.1 No third-party origins

**The dashboard may not load any asset from a host other than the gateway.** Not fonts, not a CDN, not a script tag, not an analytics beacon. Every such origin adds a DNS lookup, a TLS handshake and a round trip on a connection the operator did not choose, and it is a dependency the gateway does not control.

This is not a hypothetical: the dashboard pulled Inter, JetBrains Mono and Material Symbols from `fonts.googleapis.com` and `fonts.gstatic.com` until 2026-10-21. Two of those were render-blocking stylesheets. With the CDN blocked or slow, the app did not mount for **21 seconds** — the browser waits for a stylesheet before it runs the script that would have drawn the page. With the CDN reachable, the load event for the same build varied between 3.2 s and 12.3 s across runs, while the self-hosted build stayed within 45 ms of itself.

- Fonts are vendored into `web/src/assets` and served from the gateway's own origin. `web/src/lib/self-hosted-fonts.test.ts` fails the build if a font-CDN URL comes back.
- `font-display: swap` for text fonts, so a slow font never hides content. `font-display: block` for the icon font, because an icon drawn in the fallback face is a *wrong* glyph, and a row of wrong glyphs is worse than a row of blanks.

#### G.2 Instance the icon font, do not ship it raw

The Material Symbols variable font ships every glyph the family defines on every axis, live: **3.9 MB**. The dashboard draws a few hundred of them.

`bun run vendor:fonts` (`web/scripts/vendor-fonts.ts`) writes an instanced copy to `web/src/assets/material-symbols-outlined.woff2`: the axes the stylesheet pins anyway are pinned (`wght` 400, `GRAD` 0, `opsz` 24), `FILL` keeps its full 0..1 range because the sidebar flips it, and **every glyph is kept** — 3.9 MB → **349 KB**, and an icon name added to the catalog tomorrow still renders instead of showing as tofu.

- The file is committed and the generator is deterministic; CI never runs it.
- `web/src/lib/icon-font-budget.test.ts` pins the size budget.
- **Keep every glyph.** Subsetting to the icons in use today is smaller and breaks silently the first time someone adds an icon — the failure is a blank square, and nothing in the build catches it.

#### G.3 Serve the bundle compressed

The embedded asset handler serves what it embeds. `web/scripts/precompress.ts` writes a `.br` and a `.gz` sibling next to every compressible file, and `web/embed.go` picks the best variant the client's `Accept-Encoding` allows.

- **Compress at build time, not at request time.** The gateway runs on a 1 vCPU box and already spends its CPU streaming LLM responses; the bundle never changes between releases, so per-request compression buys nothing the build-time variant did not.
- **The pre-compression runs as part of `bun run build`**, not as a separate step someone has to remember. `vite build` clears `dist`, so a build that skips the compression leaves the gateway embedding an uncompressed bundle — the handler still works (it falls back to the original file), which is exactly why the omission is invisible until the transfer is measured. `web/embed_compression_test.go` pins the variants' existence so the omission fails the build instead.
- Brotli is preferred over gzip **on a quality tie** — Chrome sends `gzip, deflate, br` with no `q` values, and header order says nothing about preference. On the current bundle: 1200 KB → 232 KB (brotli) / 306 KB (gzip).
- **`Vary: Accept-Encoding` belongs on every negotiated response**, not only on the compressed one. The identity body and the compressed body are different bytes for the same URL; a shared cache that stored one and handed it to a client that asked for the other breaks the page.
- **A compressed variant must never be larger than the original.** The handler prefers the compressed variant whenever the client accepts it, so a variant that grew makes the client download *more* bytes than the identity body. The compressor skips a file whose variant is not smaller.
- The response must carry a `Content-Length` — `http.ServeContent` refuses to set one on a response with a `Content-Encoding`, which leaves the response chunked.
- A missing compression variant must fall back to the original file, never fail the request.
- **Replacing a stdlib handler means auditing what it did for you.** Swapping `http.FileServer` for a plain write silently dropped range support: a client asking for part of a file got the whole file with a 200, and one asking past the end got a 200 instead of a 416. The body goes through `http.ServeContent`, handed the variant's own size so a range resolves against the bytes that are on the wire.
- **Never write a stub over a built file.** The lint recipe (`mkdir -p web/dist && printf '<!doctype html>' > web/dist/index.html`) exists because `//go:embed` needs *something* to embed. Run it only when there is no build — overwriting a built `index.html` leaves its `.br` variant describing the old document, and the gateway prefers that variant.

#### G.4 Measure the first paint, not just the build

`bun run build` and `du -sh dist` say nothing about what the browser experiences. Measure the open in a real browser against a running gateway, with a **fresh context per run** (no service worker, no HTTP cache, no storage) — otherwise the second run measures the cache, not the fix.

```bash
cd web && bun run build && cd ..
# boot the gateway, then: fresh context, cache disabled, record the load event
# and the bytes actually transferred (not the decoded sizes).
```

Report three numbers: **bytes transferred**, **request count**, **load event**. The load-event spread across runs matters more than the median — the CDN-backed build varied between 3.2 s and 12.3 s, while the self-hosted build stayed within 45 ms of itself.

#### G.5 The boot screen must not be the only thing the user sees

The `Connecting to panrouter-go Localhost Gateway (:20130)...` spinner is a **full-screen gate**: it replaces the whole dashboard until every boot request resolves. Two consequences to keep in mind when touching it:

- It is the first thing an operator sees when something is wrong, so it must not become a *slower* way to find out what is wrong.
- It is a symptom, not a diagnosis. The message names the gateway, so an operator blames the gateway — when the cause was the browser's download. Do not "fix" a slow dashboard by making the spinner more informative; measure where the time goes first.

The screen stays for as long as the boot requests take, and the boot requests are `Promise.all`-ed, so it is bounded by the slowest one — but only once the *bundle* has loaded. The bundle is the long pole.

---

## 7. Upstream Sync Workflow (Step-by-Step)

When tasked with syncing a feature, bugfix, or provider from upstream:

1. **Investigate Upstream**:
   ```bash
   # Check recent upstream commits, tags, or file changes
   git -C C:/Users/ACER/Documents/Project/Panrouter log -n 5 --oneline
   # Inspect specific upstream file or test
   cat C:/Users/ACER/Documents/Project/Panrouter/open-sse/...
   ```
2. **Locate Equivalent Component**:
   - Backend: Use the **Architecture & Codebase Mapping** table in Section 2 (`internal/...`).
   - Frontend: Identify matching page/component in `web/src/components/...`.
3. **Design for Go & Svelte 5**:
   - Backend: Plan Go-specific optimizations (streaming buffers, strong types, mutexes, singleflight).
   - Frontend: Convert React logic into Svelte 5 runes (`$state`, `$derived`, `$effect`, `bind:value`).
4. **Implement & Test**:
   - Backend: Write code in `internal/...` and unit tests in `*_test.go` (table-driven tests using `testing.T`).
   - Frontend: Write/update components in `web/src/`, verify `cd web && bun run build`, **and** run `make vet-svelte`.
     `tsc -b` cannot read `.svelte` files, so a Svelte script block calling a function it never imported compiles, lints and bundles clean, then throws a `ReferenceError` the first time a user clicks it (issue #130). `make vet-svelte` is the only gate that sees that class of bug.
5. **Verify**:
   ```bash
   rtk go test ./...
   make build
   # Any change to go.mod needs the portability gate (§4.F): the five release
   # targets must still build with CGO disabled, or the "single portable binary"
   # guarantee has quietly become a per-platform build.
   for pair in $(grep -E '^CROSS_TARGETS *:=' Makefile | sed 's/.*:=[[:space:]]*//'); do
     CGO_ENABLED=0 GOOS=${pair%-*} GOARCH=${pair#*-} \
       go build -o /dev/null ./cmd/panrouter-go/ || echo "FAIL $pair"
   done
   make vet-svelte   # svelte-check ratchet — see §6.E
   # A UI change also has to clear the first-paint budget (§6.G): the bundle
   # must come from the gateway's own origin, the icon font must stay
   # instanced, and the assets must be served compressed. `go test ./web/...`
   # and `bun test src scripts` cover the contract; the numbers in the PR
   # body come from a browser measurement, not from `du -sh dist`.
   go test ./web/...
   # A CHANGELOG.md hunk in a PR is a violation of §7.6. Both forms matter:
   # the committed range catches what was pushed, the worktree the rest.
   { rtk git diff --name-only HEAD; rtk git diff --name-only main...HEAD; \
     rtk git status --porcelain | cut -c4-; } | rtk grep -qx CHANGELOG.md \
     && echo "VIOLATION: CHANGELOG.md must not appear in a PR diff (§7.6)"
   ```
   That last check is the machine-checkable half of §7.6: it prints nothing on a
   clean PR and fails loudly the moment an entry is written to the wrong file.
6. **Update Changelog (a fragment file — NEVER edit `CHANGELOG.md`)**:
   - **Create `.changes/<pr-number>-<slug>.md`.** That is the whole step. Name
     it after the PR you are opening (e.g. `.changes/219-chat-402-model-scoped.md`).
     The file body is the entry exactly as it would have appeared under
     `## [Unreleased]`: a `###` heading plus bullets covering what changed, why,
     and how it was verified. No front matter, no wrapping heading.
   - **`CHANGELOG.md` is written by exactly one thing: `make changelog-merge`, at
     release time.** If a PR's diff contains a `CHANGELOG.md` hunk, that PR is
     wrong — move the entry into a fragment and revert the hunk. A stray edit is
     also what will re-introduce the merge conflicts described below.
   - **Why a fragment instead of a shared `[Unreleased]` section.** Every PR
     prepended its entry at the top of `## [Unreleased]`, which made those few
     lines the most contested hunk in the repository: any two PRs landing in the
     same window collided there, and `## [Unreleased]` had grown to 675 lines of
     backlog. `.gitattributes` with `merge=union` does **not** fix it here —
     this repo merges through GitHub's web merge button, which ignores merge
     drivers entirely, so no setting merged them automatically. A per-PR fragment
     is a new unique file, so two concurrent PRs never share a line and cannot
     conflict. Do not propose `merge=union` or a conflict bot as the fix again.
   - **The dashboard is unaffected.** `GET /api/changelog` assembles
     `CHANGELOG.md` plus every fragment (`internal/changelogfrag`), so an entry
     appears as soon as its PR merges — no waiting for a release. Fragments
     render newest-first by PR number, numerically.
   - **At release time only:** `make changelog-merge TAG=v<version>` after
     `scripts/bump-version.sh`. It files every fragment under
     `## [TAG] - <date>`, drops the emptied `[Unreleased]` section, and clears
     `.changes/`. Contributors do not run this per PR.
   - Format reference: [`.changes/README.md`](.changes/README.md).

7. **Branch & PR Targeting (`main` ONLY — MANDATORY)**:
   - **Every pull request in this repository targets `main`.** Never open a PR
     into `dev`, and never merge into `dev`. This is the operator's standing
     decision, not a convention to weigh per-PR.
   - `dev` is the **integration** branch: work accumulates there and is merged
     onward into `main` through a single `dev` → `main` PR. It is not a merge
     target for feature branches.
   - **Branch from clean `origin/main`**, never from `dev`, a release tag, or
     another feature branch:
     ```bash
     rtk git fetch origin
     rtk git worktree add ../panrouter-go-<slug> -b fix/<slug> origin/main
     ```
   - Set the base explicitly, and pass the repo when creating the PR so a
     mismatched default cannot silently redirect it:
     ```bash
     gh pr create --repo jhopan/PanRouter-Go --base main --head fix/<slug> \
       --title "..." --body "..."
     ```
   - **A file that does not exist on `main` blocks the PR, not the branch.** If
     the code you need to fix only exists on `dev`, the PR targeting `main`
     cannot carry that fix: pointing at `main` drags every `dev` commit into
     the diff (45 commits / 169 files on the fix for the Cache Analytics 503)
     and leaves the PR `CONFLICTING`. Split instead — land the part that applies
     to `main`, and hold the rest on a branch until the `dev` → `main` PR
     lands, after which it is a one-commit cherry-pick. Say so explicitly in
     the PR body rather than quietly widening the base.
   - **Check the diff size before opening.** `gh pr view <n> --json changedFiles,
     additions` must show only the files you touched. If it shows more than
     that, the branch was cut from the wrong place — see the previous rule.
   - **`CHANGELOG.md` must not conflict, because no PR touches it.** If one does,
     the branch predates the fragment split (§7.6) or an edit slipped in: move
     that entry into a `.changes/` fragment and revert the `CHANGELOG.md` hunk.
     Never resolve an `[Unreleased]` conflict additively by hand — that is the
     manual workaround the fragments replaced.
   - **When reviewing or auditing shipped behaviour, read the fragments too.**
     `CHANGELOG.md` alone is release history: anything merged after the last tag
     lives only in `.changes/*.md`. Answering "what changed in X?" from
     `CHANGELOG.md` alone reports the previous release's fixes as if they were
     current. `GET /api/changelog` shows both, and
     `go run ./cmd/changelog-merge --tag <next> --dry-run` previews what the next
     release will contain without writing anything.
8. **Commit locally for every change — push and release wait for an explicit order.**
   The point of the commit is not tidiness, it is recoverability: work that
   exists only in the working tree cannot be recovered by `git`, and one
   `git checkout -- <path>`, `git reset --hard`, stray agent write or bad codemod
   deletes it permanently. This repository has already been through that risk
   once — a full port sat as ~1000 uncommitted files (624 modified, 12 renamed,
   365 untracked) on `main` with no remote, where a single reset would have
   destroyed it.
   - **Commit before starting the next logical change**, not at the end of the
     session. If the work is too large for one honest commit, split it by
     area (rename, sync, per-feature port, per-route batch) and commit each.
   - **Message says why, body says what proves it**: `type(scope): why` + the
     tests you ran and their result. `feat(chat): stop rotation on a 429` /
     `go test ./internal/handlers/chat -run RateLimit → ok`.
   - **Local commit is the default; pushing is an operator-gated action.**
     Do **not** run `git push`, create or update a remote branch, open/update a
     pull request, or push a tag until the operator gives an explicit,
     unambiguous order for that push (e.g. "push", "push ke GitHub", "buat PR").
     A finished change stays committed on the local branch and is reported as
     unpushed; it is never published to avoid a dirty tree. When the work is
     done, say which commits are local-only and wait.
   - **Release is a separate, operator-gated action.** Do not bump the version,
     run `scripts/bump-version.sh`, edit `version.json`/`VERSION`, file
     `CHANGELOG.md`, run `make changelog-merge`, create/push a tag, or publish a
     GitHub release until the operator explicitly asks for a release (e.g.
     "release", "rilis", "publish release"). A local commit is not permission to
     release; a release is not permission to deploy.
   - **Rolling back a bad commit is `git revert`**, never a reset of published
     work: the revert keeps the evidence of what happened, and a reset on a
     shared branch breaks everyone who already pulled it.
   - **Never commit secrets or generated state**: `.env`, tokens in
     `version.json`, `~/.panrouter/db/*.sqlite`, `web/dist` (it is built, not
     authored — it is embedded only after `make web-build`). Check
     `git status` for these before every commit.
   - **`CHANGELOG.md` still never goes into a commit** for a feature change —
     that is the fragment rule (§7.6). Only `make changelog-merge` rewrites it,
     and that commit is a release, not a change.

---

## 8. Daily Commands Cheat-Sheet

```bash
# Run unit tests
rtk go test ./...
rtk go test ./internal/providers/... -v

# Run the feature integration suite (real router, real DB, fake upstreams)
make test-integration
make vet-integration

# Build frontend SPA (Svelte 5 / Vite 8 via Bun). Also pre-compresses dist —
# the gateway serves the .br/.gz siblings (§6.G).
make web-build
# Or directly inside web/. `bun run build` pre-compresses too — keep it that
# way, or the gateway embeds an uncompressed bundle.
cd web && bun run build

# Regenerate the vendored fonts (§6.G). Only needed after a font dependency
# bump — the output is committed and deterministic.
cd web && bun run vendor:fonts

# Report the client weight budget (§6.F) after a UI change
cd web && bun run build && du -sh dist && find dist -type f -printf '%s %p\n' | sort -rn | head -8

# Svelte type-check ratchet (blocks unresolved identifiers, pins type debt)
make vet-svelte

# Go lint/dispatch ratchet (CI `lint` job: golangci-lint on the diff, govulncheck,
# oxlint, actionlint). golangci-lint reads source, but web/dist must exist or it
# reports `pattern dist/*: no matching files found` as a typecheck failure.
# The stub is written only when there is no build yet: overwriting a built
# index.html would leave its pre-compressed `.br` variant describing the old
# document, and the gateway prefers that variant.
[ -f web/dist/index.html ] || { mkdir -p web/dist && printf '<!doctype html>' > web/dist/index.html; }
golangci-lint run --new-from-rev="$(git merge-base origin/main HEAD)" ./...
go run golang.org/x/vuln/cmd/govulncheck@v1.9.0 ./...
cd web && bunx oxlint --deny-warnings
go run github.com/rhysd/actionlint/cmd/actionlint@v1.7.12
# The full 141-finding baseline (not the diff) is printed by the same command
# with no --new-from-rev; the lint step is a ratchet, not a clean tree.

# Cross-compile check (CI `cross` job: identical to the release build, then
# `file`-asserts each artifact's architecture and verifies SHA256SUMS.txt)
make cross

# Build binary (automatically builds web SPA into web/dist first)
make build

# Portability gate — required after any go.mod change (§4.F). Every release
# target must still build with CGO disabled; `make cross` does the same but
# also runs web-build, so it needs Bun. Requires web/dist to exist first
# (`make web-build`): web/embed.go is a `//go:embed all:dist` directive, so a
# fresh clone fails here for that reason rather than for portability.
for pair in $(grep -E '^CROSS_TARGETS *:=' Makefile | sed 's/.*:=[[:space:]]*//'); do
  CGO_ENABLED=0 GOOS=${pair%-*} GOARCH=${pair#*-} \
    go build -o /dev/null ./cmd/panrouter-go/ || echo "FAIL $pair"
done

# Run dev server with live go run (PORT=20130 default)
make dev

# Changelog. Per PR: write .changes/<pr-number>-<slug>.md, never CHANGELOG.md.
# Preview what the next release will contain (writes nothing):
go run ./cmd/changelog-merge --tag v1.9.11 --dry-run
# Release time only — files the fragments under ## [TAG], clears .changes/:
make changelog-merge TAG=v1.9.11

# Prove a PR does not touch CHANGELOG.md (prints nothing when clean)
{ rtk git diff --name-only HEAD; rtk git diff --name-only main...HEAD; \
  rtk git status --porcelain | cut -c4-; } | rtk grep -qx CHANGELOG.md

# Git operations (always prefix with rtk)
rtk git status
rtk git diff
```

---

## 9. Never

- **Never remove the copyright notice** in `LICENSE`. It is the entire
  attribution for two MIT projects — panrouter (decolua and contributors) and
  panrouter-go (Luqmanul Hakim). Removing it is a licence violation, not a
  cleanup.
- **Never mirror a change into PanRouter without being asked.** PanRouter stays
  the reference to read (§0), but porting a fix into it — a commit, a PR, an
  edit to that clone — happens only when the operator explicitly asks for it.
  A fix that lives here first is fine: record it as a deliberate divergence in
  the `.changes/` fragment (§7.6) and move on.
- **Never touch a remote server without an explicit, absolute instruction for
  that exact change.** "Coba cek", "jelaskan" and a pasted log are not permission
  to SSH in and change something. Read-only inspection (logs, DB queries, DNS/TLS
  probes) is fine; writing, restarting, killing, reinstalling, editing `/etc`,
  patching the DB or touching the service manager is not.
- **"Jelaskan", "cek", and "cari tahu" are read-only orders.** When the
  operator says any of those words (or their equivalents: "explain", "check",
  "find out", "how does it work"), inspect and answer only. Do not edit code,
  refactor, commit, push, bump a version, or release unless the operator
  separately asks for a change. Report findings and stop; wait for the
  instruction to implement. A question is not permission to change the
  repository, just as "jelaskan" is not permission to touch a remote server
  (see the bullet above).
- **Never fold a deployment into a release.** A release ends at the GitHub tag.
  Installing it on a box is a separate, explicit instruction.
- **Never add MITM or tunnel back by copying.** They are out of scope here by the
  operator's decision (see §1, "What NOT to port"). If they are ever needed, they
  are designed deliberately.
- **Never let a rate limit walk the pool.** See §1 drift item 2 — that pattern is
  what bans accounts. One limit, one stop.
- **Never leave a change uncommitted.** A working tree is not a backup:
  `git checkout`, `git reset --hard`, a stale agent write or a bad codemod
  deletes it with no recovery. Commit each logical change locally (§7.8), and
  report it as unpushed; only push when the operator explicitly orders it.
  A commit that was never pushed is still one disk failure away from gone, so
  say so plainly and wait for the push order rather than publishing on your own.
