package chat

// ClearAllBlockCaches drops every persisted and in-memory provider block or
// quota cache: Antigravity eligibility flags and exhausted buckets, Codex quota
// readings, Kiro monthly caps and MiniMax caps. Used by the dashboard's "Clear
// all flags" action together with db.Repo.ClearAllConnectionFlags.
func ClearAllBlockCaches() {
	ClearAntigravityIneligibleCache()
	ClearAntigravityQuotaCache()
	ClearAntigravityRevalidateState()
	ClearCodexQuotaCache()
	ResetKiroCapCache()
	ResetMiniMaxCapCache()

	kv := kvStore()
	if kv == nil {
		return
	}
	for _, scope := range []string{agIneligibleScope, AgQuotaScope, KiroCapScope, MinimaxCapScope} {
		rows, err := kv.GetKVScope(scope)
		if err != nil {
			continue
		}
		for key := range rows {
			_ = kv.DeleteKV(scope, key)
		}
	}
}
