import { createContext, use } from 'react'
import type { WatchStorageStatsResponse } from '@s4wave/sdk/session/session.pb.js'

export const setupBannerStorageThresholdBytes = 10n * 1024n * 1024n

export interface SessionStorageStatsView {
  snapshot: WatchStorageStatsResponse | null
  loading: boolean
  supported: boolean
  totalBytes: bigint
  blockCount: bigint
  setupBannerEligible: boolean
}

const loadingView: SessionStorageStatsView = {
  snapshot: null,
  loading: true,
  supported: false,
  totalBytes: 0n,
  blockCount: 0n,
  setupBannerEligible: false,
}

export const SessionStorageStatsContext =
  createContext<SessionStorageStatsView>(loadingView)

// useSessionStorageStats returns the current provider-owned session storage stats view.
export function useSessionStorageStats(): SessionStorageStatsView {
  return use(SessionStorageStatsContext)
}

export function buildSessionStorageStatsView(
  snapshot: WatchStorageStatsResponse | null,
  loading: boolean,
): SessionStorageStatsView {
  if (loading && !snapshot) {
    return loadingView
  }

  const supported = snapshot?.supported ?? false
  const totalBytes = snapshot?.totalBytes ?? 0n
  const blockCount = snapshot?.blockCount ?? 0n
  return {
    snapshot,
    loading: false,
    supported,
    totalBytes,
    blockCount,
    setupBannerEligible:
      supported && totalBytes > setupBannerStorageThresholdBytes,
  }
}
