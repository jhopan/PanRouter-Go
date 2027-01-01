import type { ProviderConnection, ProxyPool } from '../../api/client'

export interface ProxyBadgeInfo {
  /** True when the connection is bound to a pool or a legacy per-connection proxy. */
  hasAnyProxy: boolean
  /** 'success' when bound to an active pool, 'error' for inactive/missing pools and legacy proxies. */
  variant: 'success' | 'error'
  /** True when the pool came from the Agnes automatic 5-account block, not a pin. */
  isAuto: boolean
  /** "Pool: <name>" / "Auto: <name>" / "Legacy: <url>". */
  displayText: string
  /** Endpoint with credentials and path stripped, e.g. "http://proxy.example.com:8080". */
  maskedProxyUrl: string
  noProxyText: string
}

/**
 * Port of upstream ConnectionRow's proxy badge:
 *   const boundProxyPoolId = connection.providerSpecificData?.proxyPoolId
 *   boundProxyPool = pools.find(p => p.id === boundProxyPoolId)
 *   proxyBadgeVariant = success when the pool is active, error when bound to a
 *   missing/inactive pool or a legacy proxy, default otherwise.
 * The endpoint is masked via `new URL()` (protocol + hostname + port only) so
 * proxy credentials never reach the dashboard.
 *
 * An unpinned Agnes connection carries `autoProxyPoolId` from the server: the
 * 5-account block relay it egresses through. It renders as "Auto: <name>" so the
 * row names its relay without the pool being pinned on it.
 */
export function proxyBadgeInfo(
  conn: Pick<ProviderConnection, 'providerSpecificData'> & {
    autoProxyPoolId?: string | null
    autoProxyPoolName?: string | null
  },
  pools: ProxyPool[] = []
): ProxyBadgeInfo {
  const psd = (conn.providerSpecificData as Record<string, unknown> | undefined) || {}
  const poolId = typeof psd.proxyPoolId === 'string' && psd.proxyPoolId ? psd.proxyPoolId : null
  const autoPoolId =
    !poolId && typeof conn.autoProxyPoolId === 'string' && conn.autoProxyPoolId
      ? conn.autoProxyPoolId
      : null
  const effectivePoolId = poolId || autoPoolId
  const pool = effectivePoolId ? pools.find((p) => p.id === effectivePoolId) || null : null
  const autoName =
    typeof conn.autoProxyPoolName === 'string' && conn.autoProxyPoolName ? conn.autoProxyPoolName : ''

  const legacyUrl = typeof psd.connectionProxyUrl === 'string' ? psd.connectionProxyUrl : ''
  const hasLegacyProxy = psd.connectionProxyEnabled === true && !!legacyUrl
  const hasAnyProxy = !!effectivePoolId || hasLegacyProxy

  const rawProxyUrl = pool?.proxyUrl || legacyUrl
  let maskedProxyUrl = ''
  if (rawProxyUrl) {
    try {
      const parsed = new URL(rawProxyUrl)
      maskedProxyUrl = `${parsed.protocol}//${parsed.hostname}${parsed.port ? `:${parsed.port}` : ''}`
    } catch {
      maskedProxyUrl = rawProxyUrl
    }
  }

  let displayText = `Legacy: ${legacyUrl}`
  if (pool) {
    displayText = `${autoPoolId ? 'Auto' : 'Pool'}: ${pool.name}`
  } else if (autoPoolId) {
    displayText = `Auto: ${autoName || autoPoolId} (inactive/missing)`
  } else if (poolId) {
    displayText = `Pool: ${poolId} (inactive/missing)`
  }

  return {
    hasAnyProxy,
    variant: pool?.isActive === true ? 'success' : 'error',
    isAuto: !!autoPoolId,
    displayText,
    maskedProxyUrl,
    noProxyText:
      pool?.noProxy || (typeof psd.connectionNoProxy === 'string' ? psd.connectionNoProxy : '')
  }
}
