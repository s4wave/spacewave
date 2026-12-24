import { useCallback, useEffect, useReducer, useRef } from 'react'

import { ResourceClientError } from '@aptre/bldr-sdk/resource/client.js'
import { useResourceValue } from '@aptre/bldr-sdk/hooks/useResource.js'
import { useStreamingResource } from '@aptre/bldr-sdk/hooks/useStreamingResource.js'
import {
  CheckoutStatus,
  type BillingConsent,
} from '@s4wave/sdk/provider/spacewave/spacewave.pb.js'
import type { Session } from '@s4wave/sdk/session/session.js'
import { SessionContext } from '@s4wave/web/contexts/resource-contexts.js'
import { useNavigate, usePath } from '@s4wave/web/router/router-context.js'

import {
  checkoutEnded,
  checkoutReducer,
  type CheckoutState,
} from './checkout-reducer.js'
import { getCheckoutResultBaseUrl } from './checkout-url.js'
import { useCloudProviderConfig } from './useSpacewaveAuth.js'

// retryDelayMs is how long a checkout waits before the page offers to open it
// again.
const retryDelayMs = 4000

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
 * useCloudCheckout runs the Stripe checkout for the session's Cloud plan. It
 * opens the checkout in a new window and watches its status. Once the checkout
 * completes, even while it is being canceled, it replaces the /plan part of the
 * route with completedPath.
 */
export function useCloudCheckout(
  initialState: CheckoutState,
  completedPath: string,
): CloudCheckout {
  const sessionResource = SessionContext.useContext()
  const session = useResourceValue(sessionResource)
  const navigate = useNavigate()
  const path = usePath()
  const checkoutResultBaseUrl = getCheckoutResultBaseUrl(
    useCloudProviderConfig(),
  )
  const [state, dispatch] = useReducer(checkoutReducer, initialState)
  const consentRef = useRef<BillingConsent | undefined>(undefined)
  const retryTimerRef = useRef<ReturnType<typeof setTimeout> | null>(null)

  const clearRetryTimer = useCallback(() => {
    if (retryTimerRef.current) clearTimeout(retryTimerRef.current)
    retryTimerRef.current = null
  }, [])
  useEffect(() => clearRetryTimer, [clearRetryTimer])

  const complete = useCallback(() => {
    navigate({ path: path.replace(/\/plan(\/.*)?$/, completedPath) })
  }, [navigate, path, completedPath])

  // Watch the checkout status while the checkout is open.
  const checkoutStatusResource = useStreamingResource(
    sessionResource,
    useCallback(
      (sess: NonNullable<Session>, signal: AbortSignal) => {
        if (!state.polling) return (async function* () {})()
        return sess.spacewave.watchCheckoutStatus(signal)
      },
      [state.polling],
    ),
    [state.polling],
  )

  // Leave the page when the checkout completes, and offer a new checkout when
  // it ended unpaid.
  const checkoutStatus = checkoutStatusResource.value?.status
  useEffect(() => {
    if (checkoutStatus === CheckoutStatus.CheckoutStatus_COMPLETED) {
      complete()
      return
    }
    if (state.polling && checkoutEnded(checkoutStatus)) {
      clearRetryTimer()
      dispatch({ type: 'checkout_ended', status: checkoutStatus })
    }
  }, [checkoutStatus, complete, clearRetryTimer, state.polling])

  const start = useCallback(
    async (consent?: BillingConsent) => {
      if (!session || !checkoutResultBaseUrl) return
      consent ??= consentRef.current
      if (!consent) return
      consentRef.current = consent
      dispatch({ type: 'start_checkout' })
      clearRetryTimer()
      try {
        const resp = await session.spacewave.createCheckoutSession({
          successUrl: checkoutResultBaseUrl + '/checkout/success',
          cancelUrl: checkoutResultBaseUrl + '/checkout/cancel',
          consent,
        })
        if (resp.status === CheckoutStatus.CheckoutStatus_COMPLETED) {
          complete()
          return
        }

        const url = resp.checkoutUrl ?? ''
        const blocked = !!url && !window.open(url, '_blank')
        dispatch({ type: 'checkout_pending', checkoutUrl: url })
        if (blocked) {
          // Show the button at once, so the person can open Stripe with a
          // click, which the browser does not block.
          dispatch({ type: 'popup_blocked' })
          return
        }
        retryTimerRef.current = setTimeout(
          () => dispatch({ type: 'show_retry' }),
          retryDelayMs,
        )
      } catch (err) {
        // The session resource was released during the call.
        if (
          err instanceof ResourceClientError &&
          err.code === 'INVALID_RESOURCE'
        ) {
          return
        }
        const msg =
          err instanceof Error ? err.message : 'Failed to create checkout'
        if (/no active spacewave session/.test(msg)) {
          navigate({ path: '/login' })
          return
        }
        dispatch({ type: 'checkout_error', error: msg })
      }
    },
    [checkoutResultBaseUrl, session, navigate, complete, clearRetryTimer],
  )

  const cancel = useCallback(() => {
    dispatch({ type: 'reset' })
    clearRetryTimer()
    if (!session) return
    void session.spacewave.cancelCheckoutSession().then(
      (resp) => {
        if (resp.status === CheckoutStatus.CheckoutStatus_COMPLETED) complete()
      },
      () => {
        // The session resource may be released during the call.
      },
    )
  }, [session, complete, clearRetryTimer])

  const markLoading = useCallback(
    () => dispatch({ type: 'start_checkout' }),
    [],
  )

  return { state, start, markLoading, cancel }
}
