import { describe, expect, it } from 'bun:test'
import {
  AGE_VERIFICATION_URL,
  isAntigravityFlagged,
  readAntigravityEligibility,
  RESTRICTED_AGE,
  VALIDATION_REQUIRED,
} from './antigravityEligibility'

// The badge has exactly one job: tell the operator that Google flagged the
// account and hand over the verification link. It must therefore distinguish
// three states, and "nobody looked" must never read as "the account is fine".
describe('readAntigravityEligibility', () => {
  it('reads a flagged verdict with its reason and link', () => {
    const verdict = readAntigravityEligibility({
      eligible: false,
      reasonCode: 'VALIDATION_REQUIRED',
      validationUrl: 'https://accounts.google.com/v3/signin/continue?authuser=1',
    })
    expect(verdict).toEqual({
      state: 'flagged',
      reasonCode: 'VALIDATION_REQUIRED',
      validationUrl: 'https://accounts.google.com/v3/signin/continue?authuser=1',
    })
  })

  it('names the documented gate when the payload omitted the reason', () => {
    expect(readAntigravityEligibility({ eligible: false }).reasonCode).toBe(VALIDATION_REQUIRED)
  })

  it('flags without a link when the payload carried none', () => {
    const verdict = readAntigravityEligibility({ eligible: false, reasonCode: 'SOMETHING_ELSE' })
    expect(verdict.state).toBe('flagged')
    expect(verdict.reasonCode).toBe('SOMETHING_ELSE')
    expect(verdict.validationUrl).toBeNull()
  })

  it('reads a healthy verdict', () => {
    expect(readAntigravityEligibility({ eligible: true }).state).toBe('healthy')
  })

  it('treats an absent verdict as unknown, not healthy', () => {
    for (const raw of [undefined, null, {}, [], 'flagged', 0]) {
      expect(readAntigravityEligibility(raw).state).toBe('unknown')
    }
  })

  it('treats a verdict that names no state as unknown', () => {
    expect(readAntigravityEligibility({ reasonCode: 'VALIDATION_REQUIRED' }).state).toBe('unknown')
    expect(readAntigravityEligibility({ eligible: 'false' }).state).toBe('unknown')
  })

  it('ignores a non-string link rather than sending the operator to it', () => {
    expect(readAntigravityEligibility({ eligible: false, validationUrl: 42 }).validationUrl).toBeNull()
    expect(readAntigravityEligibility({ eligible: true, validationUrl: '' }).validationUrl).toBeNull()
  })
  it("falls back to Google's age check when an age refusal carries no link", () => {
    // RESTRICTED_AGE arrives as reasonCode/reasonMessage/tierId/tierName and no
    // validationUrl (measured 2026-12-08), so the operator was left without a
    // link. The Antigravity FAQ names the age-verification page as the route.
    const verdict = readAntigravityEligibility({ eligible: false, reasonCode: RESTRICTED_AGE })
    expect(verdict.state).toBe('flagged')
    expect(verdict.reasonCode).toBe(RESTRICTED_AGE)
    expect(verdict.validationUrl).toBe(AGE_VERIFICATION_URL)
  })
  it("keeps Google's own link when an age refusal carries one", () => {
    const googleLink = 'https://accounts.google.com/v3/signin/continue?authuser=2'
    const verdict = readAntigravityEligibility({
      eligible: false,
      reasonCode: RESTRICTED_AGE,
      validationUrl: googleLink,
    })
    expect(verdict.validationUrl).toBe(googleLink)
  })
})

describe('isAntigravityFlagged', () => {
  it('is true only for a flagged verdict', () => {
    expect(isAntigravityFlagged({ eligible: false })).toBe(true)
    expect(isAntigravityFlagged({ eligible: true })).toBe(false)
    expect(isAntigravityFlagged(undefined)).toBe(false)
  })
})
