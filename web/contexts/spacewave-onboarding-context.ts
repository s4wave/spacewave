import { createContext, use } from 'react'
import type { WatchOnboardingStatusResponse } from '@s4wave/sdk/provider/spacewave/spacewave.pb.js'

import { SpacewaveOnboardingProvider } from './SpacewaveOnboardingContext.js'

export interface SpacewaveOnboardingContextValue {
  // onboarding is the current Onboarding Status route-status projection, or
  // null if WatchOnboardingStatus has not emitted yet.
  onboarding: WatchOnboardingStatusResponse | null
  // isLapsed indicates a lapsed subscription (canceled, past_due_readonly, deleted).
  isLapsed: boolean
  // hasActiveBilling indicates the subscription status is active or trialing.
  // It reflects billing-subscription state only and does NOT infer activity
  // from the account lifecycle state.
  hasActiveBilling: boolean
  // isReadOnlyGrace indicates the account is in a product-visible read-only state.
  isReadOnlyGrace: boolean
  // isPendingDelete indicates the account is in the 24-hour delete-now countdown.
  isPendingDelete: boolean
  // isFunctionallyDeleted indicates the account is logically deleted.
  isFunctionallyDeleted: boolean
  // emailVerified indicates the account has at least one verified email.
  emailVerified: boolean
}

// SpacewaveOnboardingReactContext holds the active onboarding status context value.
export const SpacewaveOnboardingReactContext =
  createContext<SpacewaveOnboardingContextValue | null>(null)

function useSpacewaveOnboardingContext(): SpacewaveOnboardingContextValue {
  const context = use(SpacewaveOnboardingReactContext)
  if (!context) {
    throw new Error(
      'SpacewaveOnboarding context not found. Wrap component in SpacewaveOnboardingContext.Provider.',
    )
  }
  return context
}

// useSpacewaveOnboardingContextSafe returns the context value or null if not available.
function useSpacewaveOnboardingContextSafe(): SpacewaveOnboardingContextValue | null {
  return use(SpacewaveOnboardingReactContext)
}

// SpacewaveOnboardingContext provides Onboarding Status route state to
// spacewave session children.
export const SpacewaveOnboardingContext = {
  Provider: SpacewaveOnboardingProvider,
  useContext: useSpacewaveOnboardingContext,
  useContextSafe: useSpacewaveOnboardingContextSafe,
}
