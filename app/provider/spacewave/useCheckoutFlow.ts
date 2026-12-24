import {
  useCallback,
  useEffect,
  useEffectEvent,
  useReducer,
  useRef,
} from 'react'

import { ResourceClientError } from '@aptre/bldr-sdk/resource/client.js'
import { useResourceValue } from '@aptre/bldr-sdk/hooks/useResource.js'
import { useStreamingResource } from '@aptre/bldr-sdk/hooks/useStreamingResource.js'
import {
  CheckoutStatus,
  type CreateCheckoutSessionRequest,
} from '@s4wave/sdk/provider/spacewave/spacewave.pb.js'
import type { Session } from '@s4wave/sdk/session/session.js'
import { SessionContext } from '@s4wave/web/contexts/resource-contexts.js'

import {
  checkoutEnded,
  checkoutReducer,
  type CheckoutAction,
  type CheckoutState,
} from './checkout-reducer.js'

// retryDelayMs is how long a checkout waits before the page offers to open it
// again.
const retryDelayMs = 4000

/** CheckoutFlow is one Stripe checkout and the calls that drive it. */
export interface CheckoutFlow {
  state: CheckoutState
  dispatch: (action: CheckoutAction) => void
  // open creates the checkout, or resumes the open one, and shows it in a new
  // window. Stripe returns the person to a page under resultBaseUrl.
  open: (
    resultBaseUrl: string,
    request: Pick<CreateCheckoutSessionRequest, 'billingAccountId' | 'consent'>,
  ) => Promise<void>
  // clearRetry stops the timer that offers to open the checkout again.
  clearRetry: () => void
}

/**
 * useCheckoutFlow opens a Stripe checkout for the current session and watches
 * it until it is paid or ends. onCompleted runs once it is paid. onSignedOut
 * runs when the account has no active Cloud session; without it the flow shows
 * that as an error.
 */
export function useCheckoutFlow(
  initialState: CheckoutState,
  onCompleted: () => void,
  onSignedOut?: () => void,
): CheckoutFlow {
  const sessionResource = SessionContext.useContext()
  const session = useResourceValue(sessionResource)
  const [state, dispatch] = useReducer(checkoutReducer, initialState)
  const retryTimerRef = useRef<ReturnType<typeof setTimeout> | null>(null)

  const clearRetry = useCallback(() => {
    if (retryTimerRef.current) clearTimeout(retryTimerRef.current)
    retryTimerRef.current = null
  }, [])
  useEffect(() => clearRetry, [clearRetry])

  const complete = useCallback(() => {
    clearRetry()
    dispatch({ type: 'checkout_completed' })
    onCompleted()
  }, [clearRetry, onCompleted])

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

  // Finish when the checkout is paid, and offer a new one when it ended unpaid.
  const checkoutStatus = checkoutStatusResource.value?.status
  const handleStatus = useEffectEvent((status: CheckoutStatus | undefined) => {
    if (status === CheckoutStatus.CheckoutStatus_COMPLETED) {
      complete()
    } else if (checkoutEnded(status)) {
      clearRetry()
      dispatch({ type: 'checkout_ended', status })
    }
  })
  useEffect(() => {
    if (state.polling) handleStatus(checkoutStatus)
  }, [checkoutStatus, state.polling])

  const open = useCallback<CheckoutFlow['open']>(
    async (resultBaseUrl, request) => {
      if (!session) return
      dispatch({ type: 'start_checkout' })
      clearRetry()
      try {
        const resp = await session.spacewave.createCheckoutSession({
          ...request,
          successUrl: resultBaseUrl + '/checkout/success',
          cancelUrl: resultBaseUrl + '/checkout/cancel',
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
        if (onSignedOut && /no active spacewave session/.test(msg)) {
          onSignedOut()
          return
        }
        dispatch({ type: 'checkout_error', error: msg })
      }
    },
    [session, complete, clearRetry, onSignedOut],
  )

  return { state, dispatch, open, clearRetry }
}
