import { describe, expect, test } from 'bun:test'
import {
  buildCloudflareDeployBatch,
  buildDenoDeployBatch,
  buildTokenDeployBatch,
  formatBulkDeployPreview,
  numberedDeployName,
  splitPipeValues,
} from './deployBulk'

describe('deployBulk', () => {
  test('splits pipe-separated values cleanly and ignores empty segments', () => {
    expect(splitPipeValues(' key1 | key2 | key3 | ')).toEqual(['key1', 'key2', 'key3'])
    expect(splitPipeValues('   ')).toEqual([])
  })

  test('prefixes numbered order 1-, 2-, 3-, 4- only when deploying multiple entries', () => {
    expect(numberedDeployName('cloudflare-relay', 0, 1, 'cloudflare-relay')).toBe('cloudflare-relay')
    expect(numberedDeployName('', 0, 1, 'cloudflare-relay')).toBeUndefined()

    expect(numberedDeployName('cloudflare-relay', 0, 4, 'cloudflare-relay')).toBe('1-cloudflare-relay')
    expect(numberedDeployName('cloudflare-relay', 1, 4, 'cloudflare-relay')).toBe('2-cloudflare-relay')
    expect(numberedDeployName('cloudflare-relay', 2, 4, 'cloudflare-relay')).toBe('3-cloudflare-relay')
    expect(numberedDeployName('cloudflare-relay', 3, 4, 'cloudflare-relay')).toBe('4-cloudflare-relay')
    expect(numberedDeployName('', 1, 2, 'cloudflare-relay')).toBe('2-cloudflare-relay')
  })

  test('pairs Cloudflare account IDs and API tokens 1-to-1 or broadcasts single shared credential', () => {
    const oneToOne = buildCloudflareDeployBatch(
      'acc-1|acc-2|acc-3',
      'tok-1|tok-2|tok-3',
      'cf-edge',
    )
    expect(oneToOne.error).toBeNull()
    expect(oneToOne.entries).toEqual([
      { accountId: 'acc-1', apiToken: 'tok-1', projectName: '1-cf-edge' },
      { accountId: 'acc-2', apiToken: 'tok-2', projectName: '2-cf-edge' },
      { accountId: 'acc-3', apiToken: 'tok-3', projectName: '3-cf-edge' },
    ])

    const sharedAcc = buildCloudflareDeployBatch('acc-shared', 'tok-1|tok-2', 'cf-edge')
    expect(sharedAcc.error).toBeNull()
    expect(sharedAcc.entries).toEqual([
      { accountId: 'acc-shared', apiToken: 'tok-1', projectName: '1-cf-edge' },
      { accountId: 'acc-shared', apiToken: 'tok-2', projectName: '2-cf-edge' },
    ])

    const sharedToken = buildCloudflareDeployBatch('acc-1|acc-2', 'tok-shared', 'cf-edge')
    expect(sharedToken.error).toBeNull()
    expect(sharedToken.entries).toEqual([
      { accountId: 'acc-1', apiToken: 'tok-shared', projectName: '1-cf-edge' },
      { accountId: 'acc-2', apiToken: 'tok-shared', projectName: '2-cf-edge' },
    ])

    const mismatch = buildCloudflareDeployBatch('acc-1|acc-2', 'tok-1|tok-2|tok-3', 'cf-edge')
    expect(mismatch.entries).toEqual([])
    expect(mismatch.error).toContain('(2)')
    expect(mismatch.error).toContain('(3)')
  })

  test('handles Vercel/Netlify/Deno batches and preview formatting', () => {
    expect(buildTokenDeployBatch('v1|v2', 'my-relay', 'vercel-relay')).toEqual([
      { token: 'v1', projectName: '1-my-relay' },
      { token: 'v2', projectName: '2-my-relay' },
    ])

    const deno = buildDenoDeployBatch('d1|d2', 'org.deno.net', '')
    expect(deno.error).toBeNull()
    expect(deno.entries).toEqual([
      { token: 'd1', orgDomain: 'org.deno.net', projectName: '1-deno-relay' },
      { token: 'd2', orgDomain: 'org.deno.net', projectName: '2-deno-relay' },
    ])

    expect(formatBulkDeployPreview(['1-cf', '2-cf', '3-cf', '4-cf', '5-cf'])).toBe(
      '1-cf, 2-cf, 3-cf, … 5-cf',
    )
  })
})
