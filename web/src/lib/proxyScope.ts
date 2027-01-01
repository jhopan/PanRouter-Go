import type { ProxyPool } from '../api/client'

export function normalizePoolScope(scope?: string | null): string {
  const s = (scope || '').trim().toLowerCase()
  if (!s || s === 'all' || s === '__all__') return ''
  if (s === 'agnes-ai' || s === 'agnesai') return 'agnes'
  return s
}

export function isPoolVisibleForProvider(pool: Pick<ProxyPool, 'providerScope'>, providerId?: string | null): boolean {
  const scope = normalizePoolScope(pool.providerScope)
  if (!scope) return true
  const target = normalizePoolScope(providerId)
  if (!target) return false
  return scope === target
}

export function filterPoolsForProvider<T extends Pick<ProxyPool, 'providerScope'>>(pools: T[], providerId?: string | null): T[] {
  return pools.filter((p) => isPoolVisibleForProvider(p, providerId))
}
