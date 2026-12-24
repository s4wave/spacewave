import { useCallback } from 'react'

import { useResourceValue } from '@aptre/bldr-sdk/hooks/useResource.js'
import { SessionContext } from '@s4wave/web/contexts/resource-contexts.js'

import type { CheckoutState } from './checkout-reducer.js'
import { getBrowserCheckoutResultBaseUrl } from './checkout-url.js'
import { useBillingConsent } from './useBillingConsent.js'
import { useCheckoutFlow } from './useCheckoutFlow.js'
import { useCloudProviderConfig } from './useSpacewaveAuth.js'

export interface UseBillingAccountCheckoutOptions {
  onCompleted?: () => void
}

const idleCheckout: CheckoutState = {
  cloudExpanded: false,
  loading: false,
  showRetry: false,
  polling: false,
  error: null,
  checkoutUrl: '',
}

/**
 * useBillingAccountCheckout asks for the billing consent, then runs the Stripe
 * checkout for one billing account.
 */
export function useBillingAccountCheckout({
  onCompleted,
}: UseBillingAccountCheckoutOptions = {}) {
  const { requestConsent, consentDialog } = useBillingConsent()
  const session = useResourceValue(SessionContext.useContext())
  const checkoutResultBaseUrl = getBrowserCheckoutResultBaseUrl(
    useCloudProviderConfig(),
  )
  const complete = useCallback(() => onCompleted?.(), [onCompleted])
  const { state, dispatch, open } = useCheckoutFlow(idleCheckout, complete)

  const startCheckout = useCallback(
    async (billingAccountId: string) => {
      if (!session || !checkoutResultBaseUrl) {
        dispatch({
          type: 'checkout_error',
          error: 'Billing checkout is unavailable.',
        })
        return
      }
      const consent = await requestConsent()
      if (!consent) return
      await open(checkoutResultBaseUrl, { billingAccountId, consent })
    },
    [checkoutResultBaseUrl, session, requestConsent, open, dispatch],
  )

  const continueCheckout = useCallback(() => {
    if (state.checkoutUrl && window.open(state.checkoutUrl, '_blank')) {
      dispatch({ type: 'checkout_reopened' })
    }
  }, [state.checkoutUrl, dispatch])

  return {
    consentDialog,
    continueCheckout,
    error: state.error,
    polling: state.polling,
    showRetry: state.showRetry,
    startCheckout,
  }
}
