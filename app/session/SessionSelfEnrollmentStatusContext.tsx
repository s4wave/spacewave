import { useMemo, type ReactNode } from 'react'
import {
  useResource,
  useResourceValue,
} from '@aptre/bldr-sdk/hooks/useResource.js'
import { useStreamingResource } from '@aptre/bldr-sdk/hooks/useStreamingResource.js'

import { SessionContext } from '@s4wave/web/contexts/resource-contexts.js'

import {
  SessionSelfEnrollmentStatusContext,
  buildSessionSelfEnrollmentStatusView,
} from './session-self-enrollment-status-context.js'

export type {
  SessionSelfEnrollmentStatusView,
  SessionSelfEnrollmentVisualState,
} from './session-self-enrollment-status-context.js'

// SessionSelfEnrollmentStatusProvider owns the session self-enrollment watch.
export function SessionSelfEnrollmentStatusProvider({
  children,
}: {
  children: ReactNode
}) {
  const sessionResource = SessionContext.useContext()
  const enrollmentResource = useResource(
    sessionResource,
    async (session, signal, cleanup) =>
      cleanup(await session.spacewave.mountSharedObjectSelfEnrollment(signal)),
    [],
  )
  const enrollment = useResourceValue(enrollmentResource) ?? null
  const state = useStreamingResource(
    enrollmentResource,
    (value, signal) => value.watchState(signal),
    [],
  )
  const value = useMemo(
    () =>
      buildSessionSelfEnrollmentStatusView(
        enrollment,
        state?.value ?? null,
        state?.loading ?? true,
        state?.error ?? null,
      ),
    [enrollment, state?.error, state?.loading, state?.value],
  )

  return (
    <SessionSelfEnrollmentStatusContext.Provider value={value}>
      {children}
    </SessionSelfEnrollmentStatusContext.Provider>
  )
}
