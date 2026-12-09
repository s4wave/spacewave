import { useCallback, useMemo } from 'react'

import type { ProviderCapabilities } from '@s4wave/core/provider/provider.pb.js'
import type { GetSessionInfoResponse } from '@s4wave/sdk/session/session.pb.js'
import type { Session } from '@s4wave/sdk/session/session.js'

import { usePromise } from './usePromise.js'

// SessionInfo contains derived provider fields from a session.
export interface SessionInfo {
  // sessionInfo is the raw GetSessionInfoResponse, or undefined while loading.
  sessionInfo: GetSessionInfoResponse | null | undefined
  // loading is true while the getSessionInfo RPC is in flight.
  loading: boolean
  // error is non-null if the getSessionInfo RPC failed.
  error: Error | null
  // providerId is the provider identifier (e.g. "spacewave", "local").
  providerId: string
  // accountId is the provider account identifier.
  accountId: string
  // peerId is the session's peer ID.
  peerId: string
  // isCloud is true when the session uses a remote provider (not local).
  isCloud: boolean
  // supportsDeviceApproval is true when this session can approve SpaceLink tickets.
  supportsDeviceApproval: boolean
  // capabilities holds the provider's hosted feature flags when reported.
  capabilities?: ProviderCapabilities
  // hasHostedBilling is true when the provider manages hosted billing.
  hasHostedBilling: boolean
  // hasOrganizations is true when the provider supports multi-user organizations.
  hasOrganizations: boolean
  // hasEmailAuth is true when the provider manages account emails.
  hasEmailAuth: boolean
  // hasHostedRelay is true when the provider offers hosted relay transport.
  hasHostedRelay: boolean
  // hasPublicReadHosting is true when the provider serves public-read Spaces over HTTP.
  hasPublicReadHosting: boolean
}

// useSessionInfo fetches session info and derives common provider fields.
export function useSessionInfo(
  session: Session | null | undefined,
): SessionInfo {
  const {
    data: sessionInfo,
    loading,
    error,
  } = usePromise(
    useCallback(
      (signal: AbortSignal) =>
        session?.getSessionInfo(signal) ?? Promise.resolve(null),
      [session],
    ),
  )
  return useMemo(() => {
    const providerId =
      sessionInfo?.sessionRef?.providerResourceRef?.providerId ?? ''
    const accountId =
      sessionInfo?.sessionRef?.providerResourceRef?.providerAccountId ?? ''
    const peerId = sessionInfo?.peerId ?? ''
    const isCloud = providerId !== '' && providerId !== 'local'
    const supportsDeviceApproval =
      providerId === 'spacewave' || providerId === 'local'
    const capabilities = sessionInfo?.capabilities
    return {
      sessionInfo,
      loading,
      error,
      providerId,
      accountId,
      peerId,
      isCloud,
      supportsDeviceApproval,
      capabilities,
      hasHostedBilling: capabilities?.hasHostedBilling ?? isCloud,
      hasOrganizations: capabilities?.hasOrganizations ?? isCloud,
      hasEmailAuth: capabilities?.hasEmailAuth ?? isCloud,
      hasHostedRelay: capabilities?.hasHostedRelay ?? isCloud,
      hasPublicReadHosting: capabilities?.hasPublicReadHosting ?? isCloud,
    }
  }, [sessionInfo, loading, error])
}
