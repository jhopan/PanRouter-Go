import { describe, expect, it } from 'bun:test'
import { mediaCredentialKind } from './mediaTypes'

describe('mediaCredentialKind', () => {
  it('treats web-cookie providers as cookie auth', () => {
    expect(mediaCredentialKind({ authType: 'cookie' })).toBe('cookie')
    expect(mediaCredentialKind({ category: 'webCookie' })).toBe('cookie')
  })

  it('keeps API-key providers on apikey auth', () => {
    expect(mediaCredentialKind({ authType: 'apikey', category: 'apikey' })).toBe('apikey')
    expect(mediaCredentialKind({})).toBe('apikey')
  })
})
