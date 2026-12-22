### Dashboard: separate Limit tab and broaden banned detection

- Added a **Limit** connection tab (Active / Limit / Error / Banned) so quota-exhausted and rate-limited accounts no longer mix with Error rows. Verification gates (`VALIDATION_REQUIRED`, `RESTRICTED_AGE`) stay in Error.
- Added a visible **Needs verification** badge on connection rows carrying `providerSpecificData.verificationReason`.
- Broadened banned detection to include `account suspended`, `account has been suspended`, `account has been disabled`, `account has been deactivated`, and `account_deactivated` on both the dashboard and Antigravity error classifier.
- Verified: `go test ./internal/providers/ -run "TestClassifyError_Antigravity|TestLooksLikeAccountDeactivated" -count=1`; `bun test src/components/connections/types.test.ts -t "separates quota/rate limits"`; `bun run ratchet:svelte`; `bunx oxlint --deny-warnings`; `bun run build`.
