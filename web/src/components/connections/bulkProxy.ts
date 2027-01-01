import type { ProviderConnection } from '../../api/client'

export type ApplyProxyScope = 'selected' | 'unassigned' | 'all'

export function assignedProxyPoolId(
  conn: Pick<ProviderConnection, 'providerSpecificData'> & { proxyPoolId?: string | null },
): string | null {
  const psd = conn.providerSpecificData as Record<string, unknown> | undefined
  const raw =
    (typeof psd?.proxyPoolId === 'string' ? psd.proxyPoolId : '') ||
    (typeof conn.proxyPoolId === 'string' ? conn.proxyPoolId : '')
  const trimmed = raw.trim()
  if (!trimmed || trimmed === '__none__') return null
  return trimmed
}

export function resolveApplyProxyTargets(
  connections: ProviderConnection[],
  selectedIds: readonly string[],
  scope: ApplyProxyScope,
  firstN: number | null = null,
): ProviderConnection[] {
  let pool: ProviderConnection[]
  if (scope === 'selected') {
    const selectedSet = new Set(selectedIds)
    return connections.filter((c) => selectedSet.has(c.id))
  } else if (scope === 'unassigned') {
    pool = connections.filter((c) => assignedProxyPoolId(c) === null)
  } else {
    pool = connections
  }
  if (firstN != null && Number.isFinite(firstN) && firstN > 0) {
    return pool.slice(0, Math.floor(firstN))
  }
  return pool
}

export function toggleSelectionWithRange(
  currentSelected: readonly string[],
  orderedIds: readonly string[],
  anchorId: string | null,
  clickedId: string,
  shiftKey: boolean,
): { selected: string[]; anchorId: string } {
  const next = new Set(currentSelected)
  const shouldCheck = !next.has(clickedId)

  if (shiftKey && anchorId && anchorId !== clickedId) {
    const startIdx = orderedIds.indexOf(anchorId)
    const endIdx = orderedIds.indexOf(clickedId)
    if (startIdx !== -1 && endIdx !== -1) {
      const lo = Math.min(startIdx, endIdx)
      const hi = Math.max(startIdx, endIdx)
      for (let i = lo; i <= hi; i++) {
        if (shouldCheck) {
          next.add(orderedIds[i])
        } else {
          next.delete(orderedIds[i])
        }
      }
      return { selected: Array.from(next), anchorId: clickedId }
    }
  }

  if (shouldCheck) {
    next.add(clickedId)
  } else {
    next.delete(clickedId)
  }
  return { selected: Array.from(next), anchorId: clickedId }
}
