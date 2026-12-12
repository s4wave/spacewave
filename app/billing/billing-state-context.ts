import { createContext, use } from 'react'
import type { WatchBillingStateResponse } from '@s4wave/sdk/provider/spacewave/spacewave.pb.js'

export interface BillingStateContextValue {
  // billingAccountId is the watched billing account id, if any.
  billingAccountId?: string
  // selfServiceAllowed indicates the viewer can directly manage the subscription.
  selfServiceAllowed: boolean
  // response is the current watched billing snapshot.
  response: WatchBillingStateResponse | null
  // loading indicates the billing snapshot has not emitted yet.
  loading: boolean
}

export const BillingStateContext =
  createContext<BillingStateContextValue | null>(null)

// useBillingStateContext returns the current billing snapshot context.
export function useBillingStateContext(): BillingStateContextValue {
  const context = use(BillingStateContext)
  if (!context) {
    throw new Error(
      'Billing state context not found. Wrap component in BillingStateProvider.',
    )
  }
  return context
}

// useBillingStateContextSafe returns the billing snapshot context or null.
export function useBillingStateContextSafe(): BillingStateContextValue | null {
  return use(BillingStateContext)
}
