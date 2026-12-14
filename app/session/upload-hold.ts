import { SyncUploadHold } from '@s4wave/sdk/session/session.pb.js'

// UploadHold is why this session's cloud upload queue stopped: none, the
// account's Spacewave Cloud storage is full, or it reached its spending
// limit. Only the session holding the queue observes it.
export type UploadHold = 'none' | 'storage' | 'spending'

// uploadHoldLabels names each hold on the sync status button. They name
// Spacewave Cloud, so they never read as this browser's own quota.
export const uploadHoldLabels = {
  storage: 'Spacewave Cloud storage full',
  spending: 'Spacewave Cloud spending limit reached',
} as const satisfies Record<Exclude<UploadHold, 'none'>, string>

// uploadHoldDetails says what waits and what releases it.
const uploadHoldDetails = {
  storage:
    'Uploads from this device wait until your Spacewave Cloud storage has room. Free up space or change your plan to continue.',
  spending:
    'Uploads from this device wait until you raise your spending limit. Raise it to continue.',
} as const satisfies Record<Exclude<UploadHold, 'none'>, string>

// uploadHoldOf reads the hold from the session's cloud sync progress.
export function uploadHoldOf(hold: SyncUploadHold | undefined): UploadHold {
  switch (hold) {
    case SyncUploadHold.SyncUploadHold_STORAGE_FULL:
      return 'storage'
    case SyncUploadHold.SyncUploadHold_SPENDING_LIMIT:
      return 'spending'
    default:
      return 'none'
  }
}

// uploadHoldDetail returns the sentence under a hold's label.
export function uploadHoldDetail(hold: Exclude<UploadHold, 'none'>): string {
  return uploadHoldDetails[hold]
}
