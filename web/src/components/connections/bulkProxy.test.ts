import { describe, expect, test } from 'bun:test'
import type { ProviderConnection } from '../../api/client'
import {
  assignedProxyPoolId,
  resolveApplyProxyTargets,
  toggleSelectionWithRange,
} from './bulkProxy'

function makeConn(id: string, proxyPoolId?: string | null): ProviderConnection {
  return {
    id,
    provider: 'antigravity',
    authType: 'oauth',
    isActive: 1,
    providerSpecificData: proxyPoolId ? { proxyPoolId } : {},
  }
}

describe('bulkProxy', () => {
  const conns = [
    makeConn('ag-1', 'pool-existing'),
    makeConn('ag-2'),
    makeConn('ag-3'),
    makeConn('ag-4'),
    makeConn('ag-5'),
    makeConn('ag-6'),
    makeConn('ag-7'),
  ]

  test('resolves selected, unassigned + firstN, and all scopes cleanly', () => {
    expect(assignedProxyPoolId(conns[0])).toBe('pool-existing')
    expect(assignedProxyPoolId(conns[1])).toBeNull()

    expect(
      resolveApplyProxyTargets(conns, ['ag-4', 'ag-2'], 'selected', 1).map((c) => c.id),
    ).toEqual(['ag-2', 'ag-4'])

    expect(
      resolveApplyProxyTargets(conns, [], 'unassigned', 5).map((c) => c.id),
    ).toEqual(['ag-2', 'ag-3', 'ag-4', 'ag-5', 'ag-6'])

    expect(
      resolveApplyProxyTargets(conns, [], 'all', 3).map((c) => c.id),
    ).toEqual(['ag-1', 'ag-2', 'ag-3'])
  })

  test('supports Shift+Click contiguous range selection and deselection', () => {
    const ordered = conns.map((c) => c.id)
    const first = toggleSelectionWithRange([], ordered, null, 'ag-2', false)
    expect(first.selected).toEqual(['ag-2'])

    const rangeCheck = toggleSelectionWithRange(first.selected, ordered, first.anchorId, 'ag-6', true)
    expect(rangeCheck.selected).toEqual(['ag-2', 'ag-3', 'ag-4', 'ag-5', 'ag-6'])

    const rangeUncheck = toggleSelectionWithRange(rangeCheck.selected, ordered, 'ag-3', 'ag-5', true)
    expect(rangeUncheck.selected).toEqual(['ag-2', 'ag-6'])
  })
})
