### Fixed
- **Streaming chat requests now ask upstreams for usage and show real token counts**: `POST /v1/chat/completions` injects `stream_options.include_usage=true` when the client did not supply `stream_options` (for example Agnes streaming), so the completion log and `usageHistory` record upstream prompt/completion tokens instead of `IN 0 / OUT 0`.
- The completion `DONE` line now uses the same missing-usage estimation as the usage ledger, so providers that ignore `include_usage` still show non-zero counts in the console.
- Verified: `go test ./internal/handlers/chat/ -run "TestEnsureOpenAIStreamUsage|TestEstimateUsageIfMissing|TestHandleChatCompletions_StreamingAsksAndRecordsUsage" -count=1`; streaming/usage regression subset passed.
