import { describe, expect, it } from 'vitest'

import {
  SharedObjectHealthCommonReason,
  SharedObjectHealthStatus,
} from '@s4wave/core/sobject/sobject.pb.js'

import {
  countLabel,
  deleteBlockedReason,
  errorText,
  inviteUsesLabel,
  missingBillingLead,
  orgFailure,
  orgRecoverySummary,
} from './org-copy.js'

describe('org copy', () => {
  it('leads a failure with what did not happen', () => {
    expect(orgFailure("Couldn't repair", new Error('timeout'))).toBe(
      "Couldn't repair: timeout",
    )
    expect(errorText(new Error(''))).toBe('Something went wrong.')
    expect(errorText('plain')).toBe('plain')
    expect(errorText(null)).toBe('Something went wrong.')
  })

  it('counts in words', () => {
    expect(countLabel(1, 'member', 'members')).toBe('1 member')
    expect(countLabel(0, 'member', 'members')).toBe('0 members')
    expect(countLabel(3, 'space', 'spaces')).toBe('3 spaces')
  })

  it('says how often an invite link was used', () => {
    expect(inviteUsesLabel(undefined)).toBe('Not used yet')
    expect(inviteUsesLabel(1)).toBe('Used once')
    expect(inviteUsesLabel(4)).toBe('Used 4 times')
    expect(inviteUsesLabel(2, 10)).toBe('Used 2 of 10 times')
  })

  it('says why Delete waits', () => {
    expect(deleteBlockedReason(1)).toBe('Remove or move its 1 space first.')
    expect(deleteBlockedReason(0)).toBe("This can't be undone.")
  })

  it('tells members who can set up billing', () => {
    expect(missingBillingLead(true)).not.toContain('Ask an owner')
    expect(missingBillingLead(false)).toContain(
      'Ask an owner to set up billing.',
    )
  })

  it('describes the org data health without developer jargon', () => {
    const summaries = [
      orgRecoverySummary(null),
      orgRecoverySummary({ status: SharedObjectHealthStatus.LOADING }),
      orgRecoverySummary({
        status: SharedObjectHealthStatus.CLOSED,
        commonReason: SharedObjectHealthCommonReason.INITIAL_STATE_REJECTED,
      }),
      orgRecoverySummary({
        status: SharedObjectHealthStatus.CLOSED,
        commonReason: SharedObjectHealthCommonReason.BLOCK_NOT_FOUND,
      }),
      orgRecoverySummary({ status: SharedObjectHealthStatus.DEGRADED }),
    ]
    expect(summaries.map((s) => s.tone)).toEqual([
      'closed',
      'loading',
      'closed',
      'closed',
      'degraded',
    ])
    for (const s of summaries) {
      const text = `${s.title} ${s.description} ${s.hint}`
      expect(text).not.toMatch(
        /shared object|Alpha|reseed|reinitiali|block|root|degraded mode/i,
      )
    }
  })
})
