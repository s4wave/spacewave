import { useMemo, type ReactNode } from 'react'
import { useStreamingResource } from '@aptre/bldr-sdk/hooks/useStreamingResource.js'

import { SessionContext } from '@s4wave/web/contexts/resource-contexts.js'

import {
  SessionStorageStatsContext,
  buildSessionStorageStatsView,
} from './session-storage-stats-context.js'

export type { SessionStorageStatsView } from './session-storage-stats-context.js'

// SessionStorageStatsProvider owns the session storage-stats watch for a session UI tree.
export function SessionStorageStatsProvider({
  children,
}: {
  children: ReactNode
}) {
  const sessionResource = SessionContext.useContext()
  const resource = useStreamingResource(
    sessionResource,
    (session, signal) => session.watchStorageStats({}, signal),
    [],
  )
  const value = useMemo(
    () =>
      buildSessionStorageStatsView(
        resource?.value ?? null,
        resource?.loading ?? true,
      ),
    [resource?.loading, resource?.value],
  )

  return (
    <SessionStorageStatsContext.Provider value={value}>
      {children}
    </SessionStorageStatsContext.Provider>
  )
}
