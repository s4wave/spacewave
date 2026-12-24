import { CheckoutStatus } from '@s4wave/sdk/provider/spacewave/spacewave.pb.js'

// checkoutEnded reports whether a watched checkout status ended the checkout
// unpaid, so the flow offers a new checkout instead of waiting.
export function checkoutEnded(
  status: CheckoutStatus | undefined,
): status is CheckoutStatus {
  return (
    status === CheckoutStatus.CheckoutStatus_EXPIRED ||
    status === CheckoutStatus.CheckoutStatus_CANCELED
  )
}

// CheckoutState is the reducer state for the checkout flow.
export interface CheckoutState {
  cloudExpanded: boolean
  loading: boolean
  showRetry: boolean
  polling: boolean
  error: string | null
  checkoutUrl: string
}

// idleCheckout is the state before the person starts a checkout.
export const idleCheckout: CheckoutState = {
  cloudExpanded: false,
  loading: false,
  showRetry: false,
  polling: false,
  error: null,
  checkoutUrl: '',
}

export type CheckoutAction =
  | { type: 'start_checkout' }
  | { type: 'checkout_pending'; checkoutUrl?: string }
  | { type: 'checkout_error'; error: string }
  | { type: 'show_retry' }
  | { type: 'popup_blocked' }
  | { type: 'checkout_reopened' }
  | { type: 'checkout_completed' }
  | { type: 'checkout_ended'; status: CheckoutStatus }
  | { type: 'reset' }

export function checkoutReducer(
  state: CheckoutState,
  action: CheckoutAction,
): CheckoutState {
  switch (action.type) {
    case 'start_checkout':
      return {
        ...state,
        loading: true,
        showRetry: false,
        error: null,
        checkoutUrl: '',
        cloudExpanded: true,
      }
    case 'checkout_pending':
      return {
        ...state,
        polling: true,
        checkoutUrl: action.checkoutUrl ?? state.checkoutUrl,
      }
    case 'checkout_error':
      return { ...state, loading: false, error: action.error }
    case 'show_retry':
      return { ...state, showRetry: true }
    case 'popup_blocked':
      return { ...state, showRetry: true, loading: false }
    case 'checkout_reopened':
      return { ...state, showRetry: false }
    case 'checkout_completed':
      return {
        ...state,
        loading: false,
        showRetry: false,
        polling: false,
        checkoutUrl: '',
        error: null,
      }
    case 'checkout_ended':
      return {
        ...state,
        cloudExpanded: true,
        loading: false,
        showRetry: false,
        polling: false,
        checkoutUrl: '',
        error:
          action.status === CheckoutStatus.CheckoutStatus_EXPIRED
            ? 'Checkout expired before it was paid. You can try again.'
            : 'Checkout was canceled. You can try again.',
      }
    case 'reset':
      return idleCheckout
  }
}
