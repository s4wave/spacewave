import { describe, expect, it } from 'vitest'

import {
  NearbyTransportUnavailableReason,
  PairingStatus,
  type NearbyTransportCapability,
} from '@s4wave/sdk/session/session.pb.js'
import { AccountOutcome } from '@s4wave/core/pairing/pairing.pb.js'

import {
  describeNearbyUnavailable,
  projectNearbyPairing,
  reduceNearbyIntent,
  type NearbyIntent,
} from './nearby-pairing.js'

const available: NearbyTransportCapability = { available: true }
const emoji = ['🐶', '🌲', '🍎', '🎸', '⭐', '🚀']

// openIntent returns a beacon this screen opened as the offering side.
function openIntent(): NearbyIntent {
  return { phase: 'open', offering: true }
}

describe('reduceNearbyIntent', () => {
  it('walks quiet, starting, open, canceling, and back to quiet', () => {
    // Start a beacon from the quiet screen and record the open beacon.
    let intent: NearbyIntent = { phase: 'quiet' }
    intent = reduceNearbyIntent(intent, { kind: 'start', offering: true })
    expect(intent).toEqual({ phase: 'starting', offering: true })
    intent = reduceNearbyIntent(intent, { kind: 'started' })
    expect(intent).toEqual({ phase: 'open', offering: true })

    // Cancel the open beacon and settle once the Session acknowledges it.
    intent = reduceNearbyIntent(intent, { kind: 'cancel' })
    expect(intent).toEqual({ phase: 'canceling' })
    intent = reduceNearbyIntent(intent, { kind: 'canceled' })
    expect(intent).toEqual({ phase: 'quiet' })
  })

  it('ignores a second start and late RPC results for a left intent', () => {
    // A second start while one is in flight keeps the first attempt.
    const starting = reduceNearbyIntent(
      { phase: 'quiet' },
      { kind: 'start', offering: false },
    )
    expect(
      reduceNearbyIntent(starting, { kind: 'start', offering: true }),
    ).toBe(starting)

    // A late start result after the person canceled cannot reopen the beacon.
    const canceling = reduceNearbyIntent(starting, { kind: 'cancel' })
    expect(reduceNearbyIntent(canceling, { kind: 'started' })).toBe(canceling)
    expect(
      reduceNearbyIntent(canceling, { kind: 'start-failed', message: 'x' }),
    ).toBe(canceling)

    // A quiet screen has nothing to cancel.
    const quiet: NearbyIntent = { phase: 'quiet' }
    expect(reduceNearbyIntent(quiet, { kind: 'cancel' })).toBe(quiet)
    expect(reduceNearbyIntent(quiet, { kind: 'canceled' })).toBe(quiet)
  })

  it('lets a failed start be retried', () => {
    const failed = reduceNearbyIntent(
      { phase: 'starting', offering: true },
      { kind: 'start-failed', message: 'session is locked' },
    )
    expect(failed).toEqual({
      phase: 'start-failed',
      message: 'session is locked',
    })
    expect(
      reduceNearbyIntent(failed, { kind: 'start', offering: true }),
    ).toEqual({ phase: 'starting', offering: true })
  })
})

describe('projectNearbyPairing', () => {
  it('waits for the capability before offering anything', () => {
    expect(projectNearbyPairing(undefined, { phase: 'quiet' }, null)).toEqual({
      state: 'checking',
    })
  })

  it('states the host reason honestly on browsers, macOS, and bare hosts', () => {
    // A browser host keeps the message its Session sent.
    expect(
      projectNearbyPairing(
        {
          available: false,
          unavailableReason:
            NearbyTransportUnavailableReason.UNSUPPORTED_BROWSER,
          unavailableMessage: 'Wi-Fi Aware is not available in web browsers.',
        },
        { phase: 'quiet' },
        null,
      ),
    ).toEqual({
      state: 'unavailable',
      message: 'Wi-Fi Aware is not available in web browsers.',
    })

    // A Mac without a message gets the macOS copy, pointing at LAN and codes.
    expect(
      projectNearbyPairing(
        {
          available: false,
          unavailableReason: NearbyTransportUnavailableReason.UNSUPPORTED_MACOS,
        },
        { phase: 'quiet' },
        null,
      ),
    ).toEqual({
      state: 'unavailable',
      message:
        'Wi-Fi Aware is not supported on macOS; use shared Wi-Fi (LAN) or a pairing code.',
    })

    // A Session that reports no capability is unavailable, never offered.
    expect(projectNearbyPairing(null, openIntent(), null).state).toBe(
      'unavailable',
    )
  })

  it('names every unavailable reason', () => {
    for (const reason of [
      NearbyTransportUnavailableReason.UNKNOWN,
      NearbyTransportUnavailableReason.UNSUPPORTED_BROWSER,
      NearbyTransportUnavailableReason.UNSUPPORTED_MACOS,
      NearbyTransportUnavailableReason.UNSUPPORTED_PLATFORM,
      NearbyTransportUnavailableReason.NO_NAN_HARDWARE,
      NearbyTransportUnavailableReason.NO_SUPPLICANT,
      NearbyTransportUnavailableReason.PROBE_FAILED,
    ]) {
      expect(
        describeNearbyUnavailable({
          available: false,
          unavailableReason: reason,
        }),
      ).not.toBe('')
    }
  })

  it('keeps an unpaired device quiet and ignores a stale relay attempt', () => {
    // NoSilentPairingBeacon: no open intent means no pairing view at all.
    expect(
      projectNearbyPairing(
        available,
        { phase: 'quiet' },
        { status: PairingStatus.PairingStatus_VERIFYING_EMOJI, emoji },
      ),
    ).toEqual({ state: 'idle' })
  })

  it('follows Pair nearby open, check six emoji, and the direct link', () => {
    // OpenPairing: the open beacon waits for a nearby peer.
    expect(
      projectNearbyPairing(
        available,
        { phase: 'starting', offering: true },
        null,
      ),
    ).toEqual({ state: 'starting' })
    expect(
      projectNearbyPairing(available, openIntent(), {
        status: PairingStatus.PairingStatus_WAITING_FOR_PEER,
      }),
    ).toEqual({ state: 'searching', offering: true })

    // PeerFound: both screens show the same six emoji.
    expect(
      projectNearbyPairing(available, openIntent(), {
        status: PairingStatus.PairingStatus_VERIFYING_EMOJI,
        emoji,
        remoteLabel: 'Steam Deck',
      }),
    ).toEqual({
      state: 'verifying',
      emoji,
      remoteLabel: 'Steam Deck',
      waitingForRemote: false,
    })
    expect(
      projectNearbyPairing(available, openIntent(), {
        status: PairingStatus.PairingStatus_WAITING_FOR_REMOTE_CONFIRM,
        emoji,
      }),
    ).toMatchObject({ state: 'verifying', waitingForRemote: true })

    // ConfirmEmoji: enrollment then the direct nearby link.
    expect(
      projectNearbyPairing(available, openIntent(), {
        status: PairingStatus.PairingStatus_ENROLLING,
      }).state,
    ).toBe('enrolling')
    expect(
      projectNearbyPairing(available, openIntent(), {
        status: PairingStatus.PairingStatus_BOTH_CONFIRMED,
        remotePeerId: '12D3KooWNearby',
        remoteLabel: 'Steam Deck',
      }),
    ).toEqual({
      state: 'linked',
      remotePeerId: '12D3KooWNearby',
      remoteLabel: 'Steam Deck',
    })
  })

  it('shows the account choice before the emoji are approved', () => {
    const choice = { outcome: AccountOutcome.AccountOutcome_SIGN_IN_OFFERED }
    expect(
      projectNearbyPairing(available, openIntent(), {
        status: PairingStatus.PairingStatus_SELECTING_ACCOUNT,
        choice,
        receiving: true,
      }),
    ).toEqual({ state: 'choosing', choice, receiving: true })
  })

  it('turns each terminal status into a failure with a next step', () => {
    for (const status of [
      PairingStatus.PairingStatus_FAILED,
      PairingStatus.PairingStatus_SIGNALING_FAILED,
      PairingStatus.PairingStatus_CONNECTION_TIMEOUT,
      PairingStatus.PairingStatus_PAIRING_REJECTED,
      PairingStatus.PairingStatus_CONFIRMATION_TIMEOUT,
    ]) {
      const view = projectNearbyPairing(available, openIntent(), { status })
      expect(view.state).toBe('failed')
    }
    expect(
      projectNearbyPairing(available, openIntent(), {
        status: PairingStatus.PairingStatus_FAILED,
        errorMessage: 'driver closed',
      }),
    ).toEqual({ state: 'failed', message: 'driver closed' })
    expect(
      projectNearbyPairing(
        available,
        { phase: 'start-failed', message: 'session is locked' },
        null,
      ),
    ).toEqual({ state: 'failed', message: 'session is locked' })
  })

  it('shows cancel in progress until the beacon stops', () => {
    expect(
      projectNearbyPairing(available, { phase: 'canceling' }, null),
    ).toEqual({ state: 'canceling' })
  })
})
