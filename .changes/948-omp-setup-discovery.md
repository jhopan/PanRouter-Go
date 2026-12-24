### Oh My Pi setup instructions

- Updated the Oh My Pi guide in CLI & IDE Tools to include PanRouter's current `disableStrictTools: true` and `discovery: { type: proxy }` provider fields alongside the existing model entry.
- Verified: `bun run ratchet:svelte` (0 unresolved, 65 errors vs baseline 71), `bunx oxlint --deny-warnings`, `bun run build`.
