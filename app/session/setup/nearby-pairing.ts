import {
  NearbyTransportUnavailableReason,
  PairingStatus,
  type NearbyTransportCapability,
  type WatchPairingStatusResponse,
} from '@s4wave/sdk/session/session.pb.js'
import type { AccountChoice } from '@s4wave/core/pairing/pairing.pb.js'

// NearbyIntent is what this screen has asked the Session to do with the
// nearby pairing beacon. WatchPairingStatus reports what the engine is doing.
export type NearbyIntent =
  | { phase: 'quiet' }
  | { phase: 'starting'; offering: boolean }
  | { phase: 'open'; offering: boolean }
  | { phase: 'canceling' }
  | { phase: 'start-failed'; message: string }

// NearbyIntentEvent is a user action or an RPC result that moves the intent.
export type NearbyIntentEvent =
  | { kind: 'start'; offering: boolean }
  | { kind: 'started' }
  | { kind: 'start-failed'; message: string }
  | { kind: 'cancel' }
  | { kind: 'canceled' }

/**
 * reduceNearbyIntent moves the local Pair nearby intent. Start only leaves
 * quiet or a failed start, cancel only leaves an active intent, and a late
 * RPC result for an intent the person already left is ignored.
 */
export function reduceNearbyIntent(
  intent: NearbyIntent,
  event: NearbyIntentEvent,
): NearbyIntent {
  switch (event.kind) {
    case 'start':
      return intent.phase === 'quiet' || intent.phase === 'start-failed'
        ? { phase: 'starting', offering: event.offering }
        : intent
    case 'started':
      return intent.phase === 'starting'
        ? { phase: 'open', offering: intent.offering }
        : intent
    case 'start-failed':
      return intent.phase === 'starting'
        ? { phase: 'start-failed', message: event.message }
        : intent
    case 'cancel':
      return intent.phase === 'quiet' ? intent : { phase: 'canceling' }
    case 'canceled':
      return intent.phase === 'canceling' ? { phase: 'quiet' } : intent
  }
}

// NearbyPairing is what the Pair nearby screen shows. The states follow
// NearbyLink.tla from the person's side: unpaired and quiet (idle), Pair
// nearby open (starting, searching), check six emoji (choosing, verifying),
// and the direct nearby link (enrolling, linked). checking, unavailable,
// failed and canceling are the host and transport outcomes around them.
export type NearbyPairing =
  | { state: 'checking' }
  | { state: 'unavailable'; message: string }
  | { state: 'idle' }
  | { state: 'starting' }
  | { state: 'searching'; offering: boolean }
  | {
      state: 'choosing'
      choice: AccountChoice
      receiving: boolean
    }
  | {
      state: 'verifying'
      emoji: string[]
      remoteLabel: string
      waitingForRemote: boolean
    }
  | { state: 'enrolling'; remoteLabel: string }
  | { state: 'linked'; remotePeerId: string; remoteLabel: string }
  | { state: 'failed'; message: string }
  | { state: 'canceling' }

/**
 * describeNearbyUnavailable returns the honest reason this host cannot pair
 * nearby. The host's own message wins; the reason supplies copy when the
 * host sent none.
 */
export function describeNearbyUnavailable(
  capability: NearbyTransportCapability,
): string {
  if (capability.unavailableMessage) return capability.unavailableMessage
  switch (
    capability.unavailableReason ??
    NearbyTransportUnavailableReason.UNKNOWN
  ) {
    case NearbyTransportUnavailableReason.UNSUPPORTED_BROWSER:
      return 'Wi-Fi Aware is not available in web browsers; use a pairing code or shared Wi-Fi.'
    case NearbyTransportUnavailableReason.UNSUPPORTED_MACOS:
      return 'Wi-Fi Aware is not supported on macOS; use shared Wi-Fi (LAN) or a pairing code.'
    case NearbyTransportUnavailableReason.UNSUPPORTED_PLATFORM:
      return 'Wi-Fi Aware is not supported on this platform; use shared Wi-Fi (LAN) or a pairing code.'
    case NearbyTransportUnavailableReason.NO_NAN_HARDWARE:
      return 'No Wi-Fi Aware (NAN)-capable Wi-Fi adapter was detected on this computer.'
    case NearbyTransportUnavailableReason.NO_SUPPLICANT:
      return 'Wi-Fi Aware needs wpa_supplicant with NAN support running on this computer.'
    case NearbyTransportUnavailableReason.PROBE_FAILED:
      return 'Spacewave could not check Wi-Fi Aware on this computer.'
    case NearbyTransportUnavailableReason.UNKNOWN:
      return 'Wi-Fi Aware is not available on this device; use a pairing code instead.'
  }
}

// failureMessage returns the copy for a terminal pairing status, or null when
// the status does not end the attempt.
function failureMessage(
  status: PairingStatus,
  errorMessage: string,
): string | null {
  switch (status) {
    case PairingStatus.PairingStatus_FAILED:
    case PairingStatus.PairingStatus_SIGNALING_FAILED:
      return errorMessage || 'Nearby pairing failed.'
    case PairingStatus.PairingStatus_CONNECTION_TIMEOUT:
      return errorMessage || 'No nearby device answered in time.'
    case PairingStatus.PairingStatus_PAIRING_REJECTED:
      return errorMessage || 'The emoji did not match, so nothing was shared.'
    case PairingStatus.PairingStatus_CONFIRMATION_TIMEOUT:
      return errorMessage || 'The other device did not confirm in time.'
    default:
      return null
  }
}

/**
 * projectNearbyPairing combines the host capability, the local intent and the
 * latest WatchPairingStatus snapshot into the screen state. capability is
 * undefined while the session info loads and null when the host reports no
 * nearby transport. A status snapshot counts only while the intent is open,
 * so a stale relay-code attempt never shows on this screen.
 */
export function projectNearbyPairing(
  capability: NearbyTransportCapability | null | undefined,
  intent: NearbyIntent,
  snapshot: WatchPairingStatusResponse | null | undefined,
): NearbyPairing {
  // Wait for the host capability, and refuse honestly when it has none.
  if (capability === undefined) return { state: 'checking' }
  if (!capability?.available) {
    return {
      state: 'unavailable',
      message: describeNearbyUnavailable(capability ?? {}),
    }
  }

  // Show the local intent until the beacon is open.
  switch (intent.phase) {
    case 'quiet':
      return { state: 'idle' }
    case 'canceling':
      return { state: 'canceling' }
    case 'start-failed':
      return { state: 'failed', message: intent.message }
    case 'starting':
      return { state: 'starting' }
    case 'open':
      break
  }

  // Follow the engine's pairing status once the beacon is open.
  const status = snapshot?.status ?? PairingStatus.PairingStatus_IDLE
  const remoteLabel = snapshot?.remoteLabel || 'the nearby device'
  const failure = failureMessage(status, snapshot?.errorMessage ?? '')
  if (failure) return { state: 'failed', message: failure }
  switch (status) {
    case PairingStatus.PairingStatus_SELECTING_ACCOUNT:
      if (snapshot?.choice) {
        return {
          state: 'choosing',
          choice: snapshot.choice,
          receiving: snapshot.receiving ?? false,
        }
      }
      return {
        state: 'verifying',
        emoji: [],
        remoteLabel,
        waitingForRemote: false,
      }
    case PairingStatus.PairingStatus_PEER_CONNECTED:
    case PairingStatus.PairingStatus_VERIFYING_EMOJI:
      return {
        state: 'verifying',
        emoji: snapshot?.emoji ?? [],
        remoteLabel,
        waitingForRemote: false,
      }
    case PairingStatus.PairingStatus_WAITING_FOR_REMOTE_CONFIRM:
      return {
        state: 'verifying',
        emoji: snapshot?.emoji ?? [],
        remoteLabel,
        waitingForRemote: true,
      }
    case PairingStatus.PairingStatus_ENROLLING:
      return { state: 'enrolling', remoteLabel }
    case PairingStatus.PairingStatus_BOTH_CONFIRMED:
    case PairingStatus.PairingStatus_VERIFIED:
      return {
        state: 'linked',
        remotePeerId: snapshot?.remotePeerId ?? '',
        remoteLabel,
      }
    default:
      return { state: 'searching', offering: intent.offering }
  }
}
