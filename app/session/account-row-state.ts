import {
  SessionLockMode,
  type SessionMetadata,
} from '@s4wave/core/session/session.pb.js'

import { accountName } from './account-presentation.js'
import type { DisplayNameEditState } from './display-name-editor.js'

// AccountRowState is the one value an account row renders from, as
// AccountRow.tla models it. A row past viewing carries the name draft.
export type AccountRowState =
  | { kind: 'loading' }
  | { kind: 'named'; renamable: boolean; pin: boolean }
  | { kind: 'unnamed' }
  | { kind: 'locked' }
  | Exclude<DisplayNameEditState, { kind: 'viewing' }>

// accountRowState derives the row state from the watched metadata and the
// name edit. Only a local account that opens without a PIN can be named here.
export function accountRowState(
  meta: SessionMetadata | null,
  edit: DisplayNameEditState,
): AccountRowState {
  if (!meta) return { kind: 'loading' }
  if (edit.kind !== 'viewing') return edit
  const pin = meta.lockMode === SessionLockMode.PIN_ENCRYPTED
  if (accountName(meta)) return { kind: 'named', renamable: !pin, pin }
  return pin ? { kind: 'locked' } : { kind: 'unnamed' }
}
