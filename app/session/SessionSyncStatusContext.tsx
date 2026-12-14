import { useMemo, type ReactNode } from 'react'
import { useStreamingResource } from '@aptre/bldr-sdk/hooks/useStreamingResource.js'
import { SessionContext } from '@s4wave/web/contexts/resource-contexts.js'
import {
  SessionSyncStatusContext,
  SessionSyncSummaryContext,
  buildSessionSyncStatusView,
  type SessionSyncSummary,
} from './session-sync-status-context.js'

export type {
  SessionSyncStatusView,
  SessionSyncSummary,
} from './session-sync-status-context.js'

// only when a summary field does, so summary consumers skip the rate samples.
export function SessionSyncStatusProvider({
  children,
}: {
  children: ReactNode
}) {
  const sessionResource = SessionContext.useContext()
  const resource = useStreamingResource(
    sessionResource,
    (session, signal) => session.watchSyncStatus({}, signal),
    [],
  )
  const value = useMemo(
    () =>
      buildSessionSyncStatusView(
        resource?.value ?? null,
        resource?.loading ?? true,
        resource?.error ?? null,
      ),
    [resource?.error, resource?.loading, resource?.value],
  )
  const {
    visualState,
    loading,
    active,
    error,
    local,
    summaryLabel,
    detailLabel,
    ariaLabel,
    lastError,
    uploadHold,
  } = value
  const summary = useMemo(
    (): SessionSyncSummary => ({
      visualState,
      loading,
      active,
      error,
      local,
      summaryLabel,
      detailLabel,
      ariaLabel,
      lastError,
      uploadHold,
    }),
    [
      visualState,
      loading,
      active,
      error,
      local,
      summaryLabel,
      detailLabel,
      ariaLabel,
      lastError,
      uploadHold,
    ],
  )

  return (
    <SessionSyncSummaryContext.Provider value={summary}>
      <SessionSyncStatusContext.Provider value={value}>
        {children}
      </SessionSyncStatusContext.Provider>
    </SessionSyncSummaryContext.Provider>
  )
}
