import { useCallback, useMemo, type ReactNode } from 'react'

import { useStreamingResource } from '@aptre/bldr-sdk/hooks/useStreamingResource.js'
import { SessionContext } from '@s4wave/web/contexts/resource-contexts.js'
import type { Session } from '@s4wave/sdk/session/session.js'

import { BillingStateContext } from './billing-state-context.js'

export type { BillingStateContextValue } from './billing-state-context.js'

// BillingStateProvider watches a billing snapshot and exposes it via context.
export function BillingStateProvider(props: {
  billingAccountId?: string
  children?: ReactNode
}) {
  const sessionResource = SessionContext.useContext()
  const billingAccountId = props.billingAccountId
  const resource = useStreamingResource(
    sessionResource,
    useCallback(
      (session: NonNullable<Session>, signal: AbortSignal) =>
        session.spacewave.watchBillingState(billingAccountId, signal),
      [billingAccountId],
    ),
    [billingAccountId],
  )

  const value = useMemo(
    () => ({
      billingAccountId,
      selfServiceAllowed: !!billingAccountId,
      response: resource.value ?? null,
      loading: resource.loading && !resource.value,
    }),
    [billingAccountId, resource.loading, resource.value],
  )

  return (
    <BillingStateContext.Provider value={value}>
      {props.children}
    </BillingStateContext.Provider>
  )
}
