import { useCallback, useRef } from 'react'

import { useResourceValue } from '@aptre/bldr-sdk/hooks/useResource.js'
import {
  CheckoutStatus,
  type BillingConsent,
} from '@s4wave/sdk/provider/spacewave/spacewave.pb.js'
import { SessionContext } from '@s4wave/web/contexts/resource-contexts.js'
import { useNavigate, usePath } from '@s4wave/web/router/router-context.js'

import type { CheckoutState } from './checkout-reducer.js'
import { getCheckoutResultBaseUrl } from './checkout-url.js'
import { useCheckoutFlow } from './useCheckoutFlow.js'
import { useCloudProviderConfig } from './useSpacewaveAuth.js'

/** CloudCheckout is the state of a Cloud subscription checkout. */
export interface CloudCheckout {
  state: CheckoutState
  // start creates or resumes the checkout. A retry may omit the consent, which
  // repeats the one given last.
  start: (consent?: BillingConsent) => Promise<void>
  // markLoading shows the checkout as starting, before the consent arrives.
  markLoading: () => void
  // cancel resets the page and cancels the checkout in the background.
  cancel: () => void
}

/**
 * useCloudCheckout runs the Stripe checkout for the session's Cloud plan. Once
 * the checkout completes, even while it is being canceled, it replaces the
 * /plan part of the route with completedPath.
 */
export function useCloudCheckout(
  initialState: CheckoutState,
  completedPath: string,
): CloudCheckout {
  const session = useResourceValue(SessionContext.useContext())
  const navigate = useNavigate()
  const path = usePath()
  const checkoutResultBaseUrl = getCheckoutResultBaseUrl(
    useCloudProviderConfig(),
  )
  const consentRef = useRef<BillingConsent | undefined>(undefined)

  const complete = useCallback(() => {
    navigate({ path: path.replace(/\/plan(\/.*)?$/, completedPath) })
  }, [navigate, path, completedPath])
  const signIn = useCallback(() => navigate({ path: '/login' }), [navigate])
  const { state, dispatch, open, clearRetry } = useCheckoutFlow(
    initialState,
    complete,
    signIn,
  )

  const start = useCallback(
    async (consent?: BillingConsent) => {
      consent ??= consentRef.current
      if (!consent || !checkoutResultBaseUrl) return
      consentRef.current = consent
      await open(checkoutResultBaseUrl, { consent })
    },
    [checkoutResultBaseUrl, open],
  )

  const cancel = useCallback(() => {
    dispatch({ type: 'reset' })
    clearRetry()
    if (!session) return
    void session.spacewave.cancelCheckoutSession().then(
      (resp) => {
        if (resp.status === CheckoutStatus.CheckoutStatus_COMPLETED) complete()
      },
      () => {
        // The session resource may be released during the call.
      },
    )
  }, [session, complete, dispatch, clearRetry])

  const markLoading = useCallback(
    () => dispatch({ type: 'start_checkout' }),
    [dispatch],
  )

  return { state, start, markLoading, cancel }
}
