import { useCallback, useState } from 'react'

import { useWatchStateRpc } from '@aptre/bldr-react'
import type { Session } from '@s4wave/sdk/session/session.js'
import {
  WatchKeepLinkedCopiesRequest,
  WatchKeepLinkedCopiesResponse,
} from '@s4wave/sdk/session/session.pb.js'

import {
  failedKeepFullCopy,
  pressKeepFullCopy,
  savedKeepFullCopy,
  type KeepFullCopyAction,
  type KeepFullCopyState,
} from './keep-full-copy.js'

// KeepFullCopy is this Device's keep-full-copy switch: its state, null while
// the stored setting loads, and the press that drives it.
export interface KeepFullCopy {
  state: KeepFullCopyState | null
  press: (action: KeepFullCopyAction) => void
}

// SwitchWrite is the switch's own part of the state: its write, the value
// the last press asked for, and the value its last landed write stored with
// the setting's revision after it. The landed value holds until the watch
// reports that revision or a later one, which reflects this write or a later
// session's.
interface SwitchWrite {
  sw: KeepFullCopyState['sw']
  target: boolean
  landed: { keep: boolean; revision: bigint } | null
}

// idleWrite is a switch that has written nothing.
const idleWrite: SwitchWrite = { sw: 'idle', target: false, landed: null }

// useKeepFullCopy follows this Device's keep-full-copy setting through the
// session's WatchKeepLinkedCopies stream and writes presses with
// SetKeepLinkedCopies, as KeepFullCopy.tla draws the switch. A null session
// opens no stream. Another session's write reaches the switch through the
// watch; a write that lands shows its value until the watch sends a newer
// one, so the last writer wins.
export function useKeepFullCopy(
  session: Session | null | undefined,
): KeepFullCopy {
  // Follow the stored setting.
  const watched = useWatchStateRpc(
    useCallback(
      (_: WatchKeepLinkedCopiesRequest, signal: AbortSignal) =>
        session?.watchKeepLinkedCopies(signal) ?? null,
      [session],
    ),
    {},
    WatchKeepLinkedCopiesRequest.equals,
    WatchKeepLinkedCopiesResponse.equals,
  )

  // Combine the stored setting with the switch's write.
  const [write, setWrite] = useState<SwitchWrite>(idleWrite)
  const watchedRevision = watched?.revision ?? 0n
  const state: KeepFullCopyState | null = watched
    ? {
        keep:
          write.landed && watchedRevision < write.landed.revision
            ? write.landed.keep
            : (watched.keep ?? false),
        sw: write.sw,
        target: write.target,
      }
    : null

  // Start the write a shown press asks for, then land or fail it.
  const press = (action: KeepFullCopyAction) => {
    if (!state || !session) return
    const next = pressKeepFullCopy(state, action)
    if (!next) return
    setWrite((w) => ({ ...w, sw: next.sw, target: next.target }))
    session.setKeepLinkedCopies(next.target).then(
      (resp) => {
        const landed = savedKeepFullCopy(next)
        setWrite({
          sw: landed.sw,
          target: landed.target,
          landed: { keep: landed.keep, revision: resp.revision ?? 0n },
        })
      },
      () => {
        const failed = failedKeepFullCopy(next)
        setWrite((w) => ({ ...w, sw: failed.sw, target: failed.target }))
      },
    )
  }

  return { state, press }
}
