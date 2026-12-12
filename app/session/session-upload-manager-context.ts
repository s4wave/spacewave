import { createContext, use } from 'react'

import type { UploadManager } from '@s4wave/app/unixfs/useUploadManager.js'

// SessionUploadManagerContext holds the one upload manager for a session UI
// tree. It is null outside a provider so presentation-only surfaces (display,
// debug harnesses) that mount a UnixFS browser without a session have no
// upload manager rather than crashing.
export const SessionUploadManagerContext = createContext<UploadManager | null>(
  null,
)

// useSessionUploadManager returns the session upload manager, or null when
// mounted outside a SessionUploadManagerProvider.
export function useSessionUploadManager(): UploadManager | null {
  return use(SessionUploadManagerContext)
}
