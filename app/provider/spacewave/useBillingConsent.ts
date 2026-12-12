import { createElement, useCallback, useEffect, useRef, useState } from 'react'

import type { BillingConsent } from '@s4wave/sdk/provider/spacewave/spacewave.pb.js'

import {
  BillingConsentDialog,
  type BillingConsentChoice,
} from './BillingConsentForm.js'
import { CLOUD_OFFER } from './pricing.js'

// useBillingConsent waits for the explicit action on the displayed offer.
// Dismissal and unmount cancel the pending request without granting agreement.
export function useBillingConsent() {
  const pending = useRef<((consent?: BillingConsent) => void) | null>(null)
  const [choice, setChoice] = useState<BillingConsentChoice | null>(null)

  const finish = useCallback((consent?: BillingConsent) => {
    const resolve = pending.current
    pending.current = null
    setChoice(null)
    resolve?.(consent)
  }, [])

  useEffect(
    () => () => {
      pending.current?.()
      pending.current = null
    },
    [],
  )

  const requestConsent = useCallback(
    (
      currentLimit = CLOUD_OFFER.defaultOverageLimitCents,
      spendingOnly = false,
      offer = CLOUD_OFFER,
    ) => {
      pending.current?.()
      setChoice({ limit: currentLimit, spendingOnly, offer })
      return new Promise<BillingConsent | undefined>((resolve) => {
        pending.current = resolve
      })
    },
    [],
  )

  const consentDialog = createElement(BillingConsentDialog, {
    choice,
    onFinish: finish,
  })
  return { requestConsent, consentDialog }
}
