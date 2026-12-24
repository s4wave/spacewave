import { useCallback } from 'react'

import { useResourceValue } from '@aptre/bldr-sdk/hooks/useResource.js'
import { useSessionInfo } from '@s4wave/web/hooks/useSessionInfo.js'
import { useNavigate } from '@s4wave/web/router/router-context.js'
import { Redirect } from '@s4wave/web/router/Redirect.js'
import { SessionContext } from '@s4wave/web/contexts/resource-contexts.js'
import { SpacewaveOnboardingContext } from '@s4wave/web/contexts/spacewave-onboarding-context.js'
import { CloudConfirmationPage } from './CloudConfirmationPage.js'
import type { CheckoutState } from './checkout-reducer.js'
import { useCloudCheckout } from './useCloudCheckout.js'
import { isAccountStatusLoaded } from './account-status.js'

// idleCheckout is the state before the person starts a checkout.
const idleCheckout: CheckoutState = {
  cloudExpanded: false,
  loading: false,
  showRetry: false,
  polling: false,
  error: null,
  checkoutUrl: '',
}

// UpgradeRouter is a thin router at /plan/upgrade that reads Onboarding Status
// route state and routes to the appropriate page. If the user already has a
// subscription, it redirects to /plan/migrate (non-empty local) or the
// dashboard (no local / empty local). If no subscription exists, it renders
// the cloud confirmation page and waits for affirmative purchase consent.
export function UpgradeRouter() {
  const sessionResource = SessionContext.useContext()
  const session = useResourceValue(sessionResource)
  const ctx = SpacewaveOnboardingContext.useContextSafe()
  const onboarding = ctx?.onboarding ?? null
  const navigate = useNavigate()

  // Detect session type. Non-cloud sessions redirect to login first.
  const { providerId, isCloud: isCloudSession } = useSessionInfo(session)

  const { state, start, markLoading, cancel } = useCloudCheckout(
    idleCheckout,
    '/setup',
  )

  // Callbacks must be above conditional returns to satisfy rules of hooks.
  const handleBack = useCallback(() => {
    cancel()
    navigate({ path: '../' })
  }, [cancel, navigate])

  // Non-cloud sessions need to create a cloud account first.
  if (providerId && !isCloudSession) {
    return <Redirect to="login" />
  }

  // Wait for the cloud account snapshot to load before deciding anything. The
  // Onboarding Status is a placeholder until account_status moves past it.
  // Without this gate a pre-fetch Onboarding Status response would fall through
  // to the checkout flow below and auto-start a Stripe session for a user the
  // router already knows is subscribed.
  if (!onboarding || !isAccountStatusLoaded(onboarding.accountStatus)) {
    return null
  }

  // Subscribed callers exit the upgrade flow: either to the migration
  // wizard (if they still have a non-empty linked local session) or to the
  // session dashboard.
  if (onboarding.hasSubscription) {
    if (onboarding.hasLinkedLocal && onboarding.linkedLocalHasContent) {
      return <Redirect to="../migrate" />
    }
    return <Redirect to="../../" />
  }

  // No subscription: show the offer before requesting purchase consent.
  return (
    <CloudConfirmationPage
      loading={state.loading}
      polling={state.polling}
      showRetry={state.showRetry}
      error={state.error}
      root={!!session}
      checkoutUrl={state.checkoutUrl}
      onBack={handleBack}
      onRetry={(consent) => void start(consent)}
      onLoading={markLoading}
    />
  )
}
