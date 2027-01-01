import { describe, expect, test } from 'bun:test'
import { filterPoolsForProvider, isPoolVisibleForProvider } from './proxyScope'

describe('proxyScope', () => {
  const pools = [
    { id: 'shared', name: 'Shared Pool', providerScope: '' },
    { id: 'agnes-1', name: 'WARP-1', providerScope: 'agnes' },
  ]

  test('shared pools are visible everywhere while agnes-only pools stay hidden from other providers', () => {
    expect(isPoolVisibleForProvider(pools[0], 'antigravity')).toBe(true)
    expect(isPoolVisibleForProvider(pools[1], 'antigravity')).toBe(false)
    expect(isPoolVisibleForProvider(pools[1], 'opencode')).toBe(false)
    expect(isPoolVisibleForProvider(pools[1], 'agnes')).toBe(true)
    expect(isPoolVisibleForProvider(pools[1], 'agnes-ai')).toBe(true)

    expect(filterPoolsForProvider(pools, 'antigravity').map((p) => p.id)).toEqual(['shared'])
    expect(filterPoolsForProvider(pools, 'agnes').map((p) => p.id)).toEqual(['shared', 'agnes-1'])
  })
})
