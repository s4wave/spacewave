import {
  act,
  cleanup,
  fireEvent,
  render,
  screen,
  waitFor,
} from '@testing-library/react'
import { afterEach, describe, expect, it, vi } from 'vitest'

import {
  NearbyTransportUnavailableReason,
  PairingStatus,
  type NearbyTransportCapability,
  type StartNearbyPairingRequest,
  type WatchPairingStatusResponse,
} from '@s4wave/sdk/session/session.pb.js'
import type { Session } from '@s4wave/sdk/session/session.js'

import { PairNearbyStep } from './PairNearbyStep.js'

const emoji = ['🐶', '🌲', '🍎', '🎸', '⭐', '🚀']
const available: NearbyTransportCapability = { available: true }

// simulateNearbyEngine fakes the Session's pairing engine behind a simulated
// native Wi-Fi Aware driver: start opens the beacon, cancel clears it, and
// every WatchPairingStatus stream sends the current snapshot, then each change.
function simulateNearbyEngine() {
  // Hold the engine snapshot and wake open streams on each change.
  let current: WatchPairingStatusResponse = {
    status: PairingStatus.PairingStatus_IDLE,
  }
  let version = 0
  const waiters = new Set<() => void>()
  const publish = (next: WatchPairingStatusResponse) => {
    current = next
    version++
    for (const wake of waiters) wake()
    waiters.clear()
  }

  // Stream the snapshot until the subscriber aborts.
  const watchPairingStatus = vi.fn(
    (signal?: AbortSignal): AsyncIterable<WatchPairingStatusResponse> => ({
      async *[Symbol.asyncIterator]() {
        let seen = -1
        while (!signal?.aborted) {
          if (seen !== version) {
            seen = version
            yield current
            continue
          }
          await new Promise<void>((resolve) => {
            waiters.add(resolve)
            signal?.addEventListener('abort', () => resolve(), { once: true })
          })
        }
      },
    }),
  )

  // Start and cancel move the engine like StartNearbyAsync and Engine.Clear.
  const startNearbyPairing = vi.fn(
    async (_req?: Partial<StartNearbyPairingRequest>) => {
      publish({ status: PairingStatus.PairingStatus_WAITING_FOR_PEER })
      return {}
    },
  )
  const cancelNearbyPairing = vi.fn(async () => {
    publish({ status: PairingStatus.PairingStatus_IDLE })
  })
  const confirmSASMatch = vi.fn(async (_approved: boolean) => {})
  const selectPairingAccount = vi.fn(async () => {})
  const session = {
    watchPairingStatus,
    startNearbyPairing,
    cancelNearbyPairing,
    confirmSASMatch,
    selectPairingAccount,
  } as unknown as Session

  return {
    session,
    startNearbyPairing,
    cancelNearbyPairing,
    confirmSASMatch,
    publish: async (next: WatchPairingStatusResponse) => {
      await act(async () => publish(next))
    },
  }
}

// renderStep mounts Pair nearby for one Session and capability.
function renderStep(
  session: Session | null,
  capability: NearbyTransportCapability | null | undefined,
) {
  const onPaired = vi.fn()
  const onBack = vi.fn()
  const view = render(
    <PairNearbyStep
      session={session}
      capability={capability}
      onPaired={onPaired}
      onBack={onBack}
    />,
  )
  return { ...view, onPaired, onBack }
}

// nearbyState reads the state the step is rendering.
function nearbyState(container: HTMLElement): string | null {
  return (
    container
      .querySelector('[data-nearby-state]')
      ?.getAttribute('data-nearby-state') ?? null
  )
}

// openBeacon starts the beacon as the offering side and waits for searching.
async function openBeacon(engine: ReturnType<typeof simulateNearbyEngine>) {
  const view = renderStep(engine.session, available)
  fireEvent.click(screen.getByRole('button', { name: 'Share this account' }))
  await screen.findByText('Looking for a nearby device')
  return view
}

describe('PairNearbyStep', () => {
  afterEach(() => {
    cleanup()
  })

  it('checks the host before offering Pair nearby', () => {
    const { container } = renderStep(null, undefined)
    expect(nearbyState(container)).toBe('checking')
    expect(
      screen.queryByRole('button', { name: 'Share this account' }),
    ).toBeNull()
  })

  it('shows the honest unavailable note in a browser', () => {
    // A browser host explains itself and offers no Start control.
    const engine = simulateNearbyEngine()
    const { container } = renderStep(engine.session, {
      available: false,
      unavailableReason: NearbyTransportUnavailableReason.UNSUPPORTED_BROWSER,
      unavailableMessage:
        'Wi-Fi Aware is not available in web browsers; use a pairing code or shared Wi-Fi.',
    })
    expect(nearbyState(container)).toBe('unavailable')
    expect(screen.getByText('Pair nearby unavailable')).toBeDefined()
    expect(
      screen.getByText(
        'Wi-Fi Aware is not available in web browsers; use a pairing code or shared Wi-Fi.',
      ),
    ).toBeDefined()
    expect(
      screen.queryByRole('button', { name: 'Share this account' }),
    ).toBeNull()
    expect(screen.queryByRole('button', { name: 'Join nearby' })).toBeNull()
    expect(engine.startNearbyPairing).not.toHaveBeenCalled()
  })

  it('shows the honest unavailable note on a Mac', () => {
    const engine = simulateNearbyEngine()
    renderStep(engine.session, {
      available: false,
      unavailableReason: NearbyTransportUnavailableReason.UNSUPPORTED_MACOS,
    })
    expect(
      screen.getByText(
        'Wi-Fi Aware is not supported on macOS; use shared Wi-Fi (LAN) or a pairing code.',
      ),
    ).toBeDefined()
    expect(
      screen.queryByRole('button', { name: 'Share this account' }),
    ).toBeNull()
  })

  it('pairs over the simulated driver through six emoji to a direct link', async () => {
    // Unpaired: quiet until the person taps Share this account.
    const engine = simulateNearbyEngine()
    const { container, onPaired } = renderStep(engine.session, available)
    expect(nearbyState(container)).toBe('idle')
    fireEvent.click(screen.getByRole('button', { name: 'Share this account' }))

    // Pair nearby open: the beacon runs and waits for a peer.
    await screen.findByText('Looking for a nearby device')
    expect(engine.startNearbyPairing).toHaveBeenCalledWith({
      offering: true,
      offerCurrentAccount: false,
    })
    expect(nearbyState(container)).toBe('searching')

    // Device answers: the direct link secures, then six emoji show.
    await engine.publish({
      status: PairingStatus.PairingStatus_PEER_CONNECTED,
      remotePeerId: '12D3KooWNearby',
    })
    await screen.findByText('Securing the direct link with the nearby device…')
    await engine.publish({
      status: PairingStatus.PairingStatus_VERIFYING_EMOJI,
      remotePeerId: '12D3KooWNearby',
      remoteLabel: 'Steam Deck',
      emoji,
    })
    await screen.findByText('Check six emoji')
    const grid = screen.getByLabelText('Verification emoji')
    expect(grid.children).toHaveLength(6)
    expect(grid.textContent).toBe(emoji.join(''))

    // Both confirm emoji: this side approves and waits for the other.
    fireEvent.click(screen.getByRole('button', { name: 'Yes, they match' }))
    await waitFor(() =>
      expect(engine.confirmSASMatch).toHaveBeenCalledWith(true),
    )
    await engine.publish({
      status: PairingStatus.PairingStatus_WAITING_FOR_REMOTE_CONFIRM,
      remoteLabel: 'Steam Deck',
      emoji,
    })
    await screen.findByText('Waiting for Steam Deck to confirm the same emoji.')
    await engine.publish({
      status: PairingStatus.PairingStatus_ENROLLING,
      remoteLabel: 'Steam Deck',
    })
    await screen.findByText('Connecting account')

    // Direct nearby link: the badge shows and Continue hands off the peer.
    await engine.publish({
      status: PairingStatus.PairingStatus_BOTH_CONFIRMED,
      remotePeerId: '12D3KooWNearby',
      remoteLabel: 'Steam Deck',
    })
    await screen.findByText('Direct nearby link')
    expect(screen.getByLabelText('Link: Direct nearby')).toBeDefined()
    fireEvent.click(screen.getByRole('button', { name: 'Continue' }))
    expect(onPaired).toHaveBeenCalledWith('12D3KooWNearby')
    expect(engine.cancelNearbyPairing).not.toHaveBeenCalled()
  })

  it('joins the nearby account when the person picks Join nearby', async () => {
    const engine = simulateNearbyEngine()
    renderStep(engine.session, available)
    fireEvent.click(screen.getByRole('button', { name: 'Join nearby' }))
    await screen.findByText('Looking for a nearby device')
    expect(engine.startNearbyPairing).toHaveBeenCalledWith({
      offering: false,
      offerCurrentAccount: true,
    })
  })

  it('cancels an open beacon back to the quiet state', async () => {
    // Open the beacon, then cancel it from the searching view.
    const engine = simulateNearbyEngine()
    const { container } = await openBeacon(engine)
    fireEvent.click(screen.getByRole('button', { name: 'Cancel' }))

    // The Session stops the beacon and the step returns to unpaired quiet.
    await waitFor(() => expect(nearbyState(container)).toBe('idle'))
    expect(engine.cancelNearbyPairing).toHaveBeenCalledOnce()
    expect(
      screen.getByRole('button', { name: 'Share this account' }),
    ).toBeDefined()
  })

  it('rejects mismatched emoji and stops the beacon', async () => {
    // Reach the six-emoji check.
    const engine = simulateNearbyEngine()
    const { container } = await openBeacon(engine)
    await engine.publish({
      status: PairingStatus.PairingStatus_VERIFYING_EMOJI,
      emoji,
    })
    await screen.findByText('Check six emoji')

    // A mismatch sends the rejection, cancels, and returns to quiet.
    fireEvent.click(screen.getByRole('button', { name: 'No, cancel' }))
    await waitFor(() => expect(nearbyState(container)).toBe('idle'))
    expect(engine.confirmSASMatch).toHaveBeenCalledWith(false)
    expect(engine.cancelNearbyPairing).toHaveBeenCalledOnce()
  })

  it('reports a timeout and retries from the quiet state', async () => {
    // The beacon times out with no nearby answer.
    const engine = simulateNearbyEngine()
    const { container } = await openBeacon(engine)
    await engine.publish({
      status: PairingStatus.PairingStatus_CONNECTION_TIMEOUT,
    })
    await screen.findByText('Pair nearby stopped')
    expect(screen.getByText('No nearby device answered in time.')).toBeDefined()

    // Try again clears the engine and offers Pair nearby afresh.
    fireEvent.click(screen.getByRole('button', { name: 'Try again' }))
    await waitFor(() => expect(nearbyState(container)).toBe('idle'))
    expect(engine.cancelNearbyPairing).toHaveBeenCalledOnce()
  })

  it('shows a start failure from the Session', async () => {
    const engine = simulateNearbyEngine()
    engine.startNearbyPairing.mockRejectedValueOnce(
      new Error('session is locked'),
    )
    renderStep(engine.session, available)
    fireEvent.click(screen.getByRole('button', { name: 'Share this account' }))
    await screen.findByText('session is locked')
    expect(screen.getByText('Pair nearby stopped')).toBeDefined()
  })

  it('stops the beacon when the person goes back', async () => {
    const engine = simulateNearbyEngine()
    const { onBack } = await openBeacon(engine)
    fireEvent.click(screen.getByRole('button', { name: 'Back' }))
    expect(onBack).toHaveBeenCalledOnce()
    await waitFor(() =>
      expect(engine.cancelNearbyPairing).toHaveBeenCalledOnce(),
    )
  })
})
