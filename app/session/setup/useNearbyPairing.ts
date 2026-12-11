import { useCallback, useReducer } from 'react'
import { useWatchStateRpc } from '@aptre/bldr-react'

import type { AccountOutcome } from '@s4wave/core/pairing/pairing.pb.js'
import type { NearbyTransportCapability } from '@s4wave/sdk/session/session.pb.js'
import type { Session } from '@s4wave/sdk/session/session.js'

import {
  projectNearbyPairing,
  reduceNearbyIntent,
  type NearbyIntent,
  type NearbyPairing,
} from './nearby-pairing.js'

// NearbyPairingControls is the Pair nearby screen state and its actions.
export interface NearbyPairingControls {
  // view is the current screen state.
  view: NearbyPairing
  // start opens the nearby beacon, offering this account or joining the
  // nearby device's account.
  start: (offering: boolean) => Promise<void>
  // cancel stops the beacon or the exchange and returns to the quiet state.
  cancel: () => Promise<void>
  // confirm sends this person's six-emoji decision; a mismatch also cancels.
  confirm: (approved: boolean) => Promise<void>
  // choose proposes the account relationship before both sides approve.
  choose: (outcome: AccountOutcome) => Promise<void>
}

// isSameIntent compares watch requests by identity: each opened beacon is a
// new intent object, so a new attempt starts a new status stream.
function isSameIntent(a: NearbyIntent, b: NearbyIntent): boolean {
  return a === b
}

// errorText returns an Error's message or the fallback copy.
function errorText(cause: unknown, fallback: string): string {
  return cause instanceof Error && cause.message ? cause.message : fallback
}

/**
 * useNearbyPairing runs the Pair nearby flow for session. capability is
 * undefined while session info loads and null when the host reports no
 * nearby transport. WatchPairingStatus streams only while this screen holds an
 * open beacon, and each new beacon starts a fresh stream so an earlier
 * attempt's status never shows.
 */
export function useNearbyPairing(
  session: Session | null | undefined,
  capability: NearbyTransportCapability | null | undefined,
): NearbyPairingControls {
  // Hold the local intent and follow the engine status while the beacon is open.
  const [intent, dispatch] = useReducer(reduceNearbyIntent, {
    phase: 'quiet',
  })
  const watchStatus = useCallback(
    (_: NearbyIntent, signal: AbortSignal) =>
      session ? session.watchPairingStatus(signal) : null,
    [session],
  )
  const snapshot = useWatchStateRpc(
    watchStatus,
    intent.phase === 'open' ? intent : null,
    isSameIntent,
  )

  // Start the beacon once from a quiet or failed-start screen.
  const startable = intent.phase === 'quiet' || intent.phase === 'start-failed'
  const start = useCallback(
    async (offering: boolean) => {
      if (!session || !startable) return
      dispatch({ kind: 'start', offering })
      try {
        await session.startNearbyPairing({
          offering,
          offerCurrentAccount: !offering,
        })
        dispatch({ kind: 'started' })
      } catch (cause) {
        dispatch({
          kind: 'start-failed',
          message: errorText(cause, 'Pair nearby could not start.'),
        })
      }
    },
    [session, startable],
  )

  // Stop the beacon and any exchange, then return to the quiet state.
  const cancel = useCallback(async () => {
    dispatch({ kind: 'cancel' })
    try {
      await session?.cancelNearbyPairing()
    } finally {
      dispatch({ kind: 'canceled' })
    }
  }, [session])

  // Send the emoji decision; a mismatch closes the attempt.
  const confirm = useCallback(
    async (approved: boolean) => {
      await session?.confirmSASMatch(approved)
      if (!approved) await cancel()
    },
    [session, cancel],
  )

  // Propose the account relationship for both devices to approve.
  const choose = useCallback(
    async (outcome: AccountOutcome) => {
      await session?.selectPairingAccount(outcome)
    },
    [session],
  )

  return {
    view: projectNearbyPairing(capability, intent, snapshot),
    start,
    cancel,
    confirm,
    choose,
  }
}
