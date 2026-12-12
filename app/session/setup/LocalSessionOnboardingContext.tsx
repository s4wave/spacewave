import type { ReactNode } from 'react'
import type { SessionMetadata } from '@s4wave/core/session/session.pb.js'

import {
  LocalSessionOnboardingReactContext,
  useSessionOnboardingState,
} from './local-session-onboarding-context.js'

export type {
  LocalSessionOnboardingContextValue,
  LocalSessionOnboardingUpdate,
} from './local-session-onboarding-context.js'

export function LocalSessionOnboardingProvider({
  metadata,
  children,
}: {
  metadata?: SessionMetadata
  children?: ReactNode
}) {
  const value = useSessionOnboardingState(metadata)

  return (
    <LocalSessionOnboardingReactContext.Provider value={value}>
      {children}
    </LocalSessionOnboardingReactContext.Provider>
  )
}
