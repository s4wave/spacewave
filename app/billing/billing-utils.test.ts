import { describe, expect, it, vi } from 'vitest'

import {
  billingRenewalText,
  deleteBillingAccountDisabledReason,
  pressFailureText,
  statusLabel,
} from './billing-utils.js'

vi.mock('@s4wave/sdk/provider/spacewave/spacewave.pb.js', () => ({
  AccountLifecycleState: {},
  BillingInterval: { BillingInterval_MONTH: 1 },
  BillingStatus: {
    BillingStatus_NONE: 0,
    BillingStatus_ACTIVE: 2,
    BillingStatus_TRIALING: 3,
    BillingStatus_PAST_DUE: 4,
    BillingStatus_CANCELED: 5,
    BillingStatus_PAST_DUE_READONLY: 6,
    BillingStatus_LAPSED: 7,
    BillingStatus_DELETED: 8,
  },
}))

describe('billingRenewalText', () => {
  const at = 1735776000000n
  const date = new Date(Number(at)).toLocaleDateString()

  it('says Renews for an active plan and Ends once cancellation is scheduled', () => {
    expect(billingRenewalText({ status: 2, currentPeriodEnd: at })).toBe(
      `Renews ${date}`,
    )
    expect(
      billingRenewalText({ status: 2, cancelAt: at, currentPeriodEnd: 1n }),
    ).toBe(`Ends ${date}`)
  })

  it('says Period ends while a balance is due and nothing once ended', () => {
    expect(billingRenewalText({ status: 4, currentPeriodEnd: at })).toBe(
      `Period ends ${date}`,
    )
    expect(billingRenewalText({ status: 5, currentPeriodEnd: at })).toBe('')
    expect(billingRenewalText({ status: 2 })).toBe('')
  })
})

describe('pressFailureText', () => {
  it('names the press before the error and closes the sentence', () => {
    expect(pressFailureText("Couldn't open Stripe.", 'timeout')).toBe(
      "Couldn't open Stripe. timeout.",
    )
    expect(pressFailureText("Couldn't open Stripe.", 'Try again!')).toBe(
      "Couldn't open Stripe. Try again!",
    )
    expect(pressFailureText("Couldn't open Stripe.", '  ')).toBe(
      "Couldn't open Stripe.",
    )
  })
})

describe('owner-facing billing copy', () => {
  it('says Status unavailable rather than Unknown', () => {
    expect(statusLabel(99 as never)).toBe('Status unavailable')
  })

  it('explains each reason a billing account cannot be deleted yet', () => {
    expect(deleteBillingAccountDisabledReason(2, 0)).toBe(
      'Cancel the subscription before deleting this billing account.',
    )
    expect(deleteBillingAccountDisabledReason(6, 0)).toMatch(/unpaid balance/)
    expect(deleteBillingAccountDisabledReason(5, 1)).toMatch(/^Detach /)
    expect(deleteBillingAccountDisabledReason(0, 0)).toBeNull()
  })
})
