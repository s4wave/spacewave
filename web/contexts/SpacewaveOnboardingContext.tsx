import { useMemo, type ReactNode } from 'react'
import {
  type WatchOnboardingStatusResponse,
  BillingStatus,
  AccountLifecycleState,
} from '@s4wave/sdk/provider/spacewave/spacewave.pb.js'

import {
  SpacewaveOnboardingReactContext,
  type SpacewaveOnboardingContextValue,
} from './spacewave-onboarding-context.js'

export type { SpacewaveOnboardingContextValue } from './spacewave-onboarding-context.js'

// SpacewaveOnboardingProvider projects Onboarding Status route state to session children.
export function SpacewaveOnboardingProvider({
  onboarding,
  children,
}: {
  onboarding: WatchOnboardingStatusResponse | null
  children?: ReactNode
}) {
  const value: SpacewaveOnboardingContextValue = useMemo(() => {
    const status = onboarding?.subscriptionStatus
    const lifecycleState = onboarding?.lifecycleState
    const isPendingDelete =
      lifecycleState ===
      AccountLifecycleState.AccountLifecycleState_PENDING_DELETE_READONLY
    const isReadOnlyGrace =
      lifecycleState ===
        AccountLifecycleState.AccountLifecycleState_CANCELED_GRACE_READONLY ||
      lifecycleState ===
        AccountLifecycleState.AccountLifecycleState_LAPSED_READONLY ||
      status === BillingStatus.BillingStatus_CANCELED ||
      status === BillingStatus.BillingStatus_PAST_DUE_READONLY ||
      status === BillingStatus.BillingStatus_LAPSED
    const isFunctionallyDeleted =
      lifecycleState ===
        AccountLifecycleState.AccountLifecycleState_DELETED_PENDING_PURGE ||
      lifecycleState === AccountLifecycleState.AccountLifecycleState_DELETED ||
      status === BillingStatus.BillingStatus_DELETED
    return {
      onboarding,
      isLapsed: isPendingDelete || isReadOnlyGrace || isFunctionallyDeleted,
      hasActiveBilling:
        status === BillingStatus.BillingStatus_ACTIVE ||
        status === BillingStatus.BillingStatus_TRIALING,
      isPendingDelete,
      isReadOnlyGrace,
      isFunctionallyDeleted,
      emailVerified: !!onboarding?.emailVerified,
    }
  }, [onboarding])

  return (
    <SpacewaveOnboardingReactContext.Provider value={value}>
      {children}
    </SpacewaveOnboardingReactContext.Provider>
  )
}
