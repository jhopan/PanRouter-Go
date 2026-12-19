### Fixed
- **Combo "Add Models Manually" now opens the model picker.** `CombosView`
  rendered `CreateComboModal` without the required `onOpenModelPicker` prop, so
  clicking the button (or the empty-state add action) called `undefined` and no
  picker appeared. Wired it to `openModelPicker('combo')`; added an `Add Model`
  button to the empty models state, matching the reference combo form.
  `svelte-check` dropped from 72 to 71 errors (baseline updated).

Verification: `bun run ratchet:svelte`, `bunx oxlint --deny-warnings`,
`bun run build`.
