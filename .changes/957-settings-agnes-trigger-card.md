### Fixed
- **Agnes WARP relay cooldown trigger settings are now on the live Settings page.** The trigger token and cooldown URL card was added to `SettingsView.svelte`, which is no longer rendered anywhere — the Settings tab renders `ProfileSettingsView.svelte`. The card now lives in `ProfileSettingsView.svelte` (Routing section) and saves through the existing Save Changes handler: token write-only, clear checkbox, optional URL override.
- Verified with `cd web && bunx oxlint --deny-warnings && bun run ratchet:svelte && bun run build`.
