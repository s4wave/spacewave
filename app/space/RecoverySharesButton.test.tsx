import { afterEach, describe, expect, it, vi } from 'vitest'
import {
  act,
  cleanup,
  fireEvent,
  render,
  screen,
  waitFor,
} from '@testing-library/react'

import type {
  QuorumHealthState,
  SpaceSharingState,
} from '@s4wave/sdk/space/space.pb.js'
import type { EngineWorldState } from '@s4wave/sdk/world/engine-state.js'
import { SpaceContainerContext } from '@s4wave/web/contexts/space-container-context.js'
import { toast } from '@s4wave/web/ui/toast.js'

import { SpaceQuorumBanner } from './SpaceQuorumBanner.js'
import { SpaceRecoverySection } from './SpaceRecoverySection.js'

const h = vi.hoisted(() => ({
  createRecoveryShares: vi.fn(),
  confirmRecoveryShares: vi.fn(),
}))

vi.mock('@s4wave/web/contexts/resource-contexts.js', () => ({
  SpaceContext: { useContext: () => ({ value: h }) },
}))

vi.mock('@s4wave/web/ui/toast.js', () => ({
  toast: { error: vi.fn(), info: vi.fn() },
}))

const envelope = { envelopeId: 'env-new', recoveryPeerId: 'peer' }
const offer = {
  envelope,
  shares: ['SWREC1-alpha', 'SWREC1-beta', 'SWREC1-gamma'],
  sharesNeeded: 2,
}

// phantom is a healthy Space holding the envelope an older build made, whose
// shares nobody was shown.
const phantom: QuorumHealthState = {
  quorumUp: true,
  hasRecoveryEnvelope: true,
  recoveryEnvelopeId: 'env-phantom',
  sharesNeeded: 2,
  totalShares: 3,
}

function renderRecovery(
  health: QuorumHealthState,
  sharing: SpaceSharingState = { canSetControl: true },
) {
  const resource = {
    value: null,
    loading: false,
    error: null,
    retry: vi.fn(),
  }
  return render(
    <SpaceContainerContext.Provider
      spaceId="test-space"
      spaceState={{ ready: true }}
      spaceSharingState={sharing}
      quorumHealthState={health}
      onOpenRecovery={vi.fn()}
      spaceWorldResource={resource}
      spaceWorld={{} as EngineWorldState}
      navigateToRoot={vi.fn()}
      navigateToObjects={vi.fn()}
      openObjectInNewTab={vi.fn()}
      navigateToSubPath={vi.fn()}
    >
      <SpaceQuorumBanner />
      <SpaceRecoverySection />
    </SpaceContainerContext.Provider>,
  )
}

// openCheck creates shares and moves on to typing them back.
async function openCheck() {
  h.createRecoveryShares.mockResolvedValueOnce(offer)
  fireEvent.click(screen.getByRole('button', { name: 'Get recovery shares' }))
  await screen.findByText('SWREC1-alpha')
  fireEvent.click(screen.getByRole('button', { name: 'I saved them' }))
}

function typeShare(n: number, value: string) {
  fireEvent.change(screen.getByLabelText(`Saved share ${n}`), {
    target: { value },
  })
}

describe('recovery shares', () => {
  afterEach(() => {
    cleanup()
    vi.resetAllMocks()
    localStorage.clear()
    sessionStorage.clear()
  })

  it('does not claim recovery for an envelope nobody has shares of', () => {
    renderRecovery(phantom)
    expect(screen.getByText('Recovery is not set up')).toBeDefined()
    expect(screen.queryByText(/Recovery is set up/)).toBeNull()
    expect(
      screen.getByRole('button', { name: 'Get recovery shares' }),
    ).toBeDefined()
  })

  it('does not offer to recover with shares nobody holds', () => {
    renderRecovery({ ...phantom, quorumUp: false, degraded: true })
    expect(screen.queryByRole('button')).toBeNull()
    expect(screen.queryByText(/Enter your recovery shares/)).toBeNull()
    expect(screen.getByTestId('space-quorum-banner').textContent).toContain(
      'waits until enough members are back.',
    )
  })

  it('offers no shares to a member who cannot change control', () => {
    renderRecovery(phantom, { canSetControl: false })
    expect(screen.queryByRole('button')).toBeNull()
  })

  it('uses the shares only after the owner types some back', async () => {
    renderRecovery(phantom)
    await openCheck()

    // The shares leave the screen, and an incomplete copy cannot be confirmed.
    expect(screen.queryByText('SWREC1-alpha')).toBeNull()
    const confirm = screen.getByRole('button', { name: 'Confirm' })
    typeShare(1, 'SWREC1-gamma')
    expect(confirm.hasAttribute('disabled')).toBe(true)
    expect(h.confirmRecoveryShares).not.toHaveBeenCalled()

    // Shares that do not match change nothing and can be corrected.
    h.confirmRecoveryShares.mockResolvedValueOnce({ accepted: false })
    typeShare(2, 'SWREC1-typo')
    fireEvent.click(confirm)
    await waitFor(() =>
      expect(screen.getByRole('alert').textContent).toBe(
        "Those shares don't match. Check your copies.",
      ),
    )
    expect(toast.info).not.toHaveBeenCalled()

    // The right ones put the envelope in use.
    h.confirmRecoveryShares.mockResolvedValueOnce({ accepted: true })
    typeShare(2, 'SWREC1-alpha')
    fireEvent.click(confirm)
    await waitFor(() => expect(screen.queryByRole('dialog')).toBeNull())
    expect(h.confirmRecoveryShares).toHaveBeenLastCalledWith({
      envelope,
      shares: ['SWREC1-gamma', 'SWREC1-alpha'],
    })
    expect(toast.info).toHaveBeenCalledWith('Recovery is set up')

    // Nothing was kept in the browser.
    expect(localStorage.length).toBe(0)
    expect(sessionStorage.length).toBe(0)
  })

  it('says when the shares wait for the group', async () => {
    renderRecovery(phantom)
    await openCheck()
    h.confirmRecoveryShares.mockResolvedValueOnce({
      accepted: true,
      awaitingGroup: true,
    })
    typeShare(1, 'SWREC1-alpha')
    typeShare(2, 'SWREC1-beta')
    fireEvent.click(screen.getByRole('button', { name: 'Confirm' }))
    await waitFor(() =>
      expect(toast.info).toHaveBeenCalledWith(
        'Waiting for the group',
        expect.any(Object),
      ),
    )
    expect(toast.info).not.toHaveBeenCalledWith('Recovery is set up')
  })

  it('keeps the shares on screen when the Space cannot save them', async () => {
    renderRecovery(phantom)
    await openCheck()
    h.confirmRecoveryShares.mockRejectedValueOnce(new Error('offline'))
    typeShare(1, 'SWREC1-alpha')
    typeShare(2, 'SWREC1-beta')
    fireEvent.click(screen.getByRole('button', { name: 'Confirm' }))
    await waitFor(() =>
      expect(screen.getByRole('alert').textContent).toBe(
        "Couldn't set up recovery. offline",
      ),
    )
    fireEvent.click(screen.getByRole('button', { name: 'Back' }))
    expect(screen.getByText('SWREC1-alpha')).toBeDefined()
  })

  it('forgets the shares when the owner closes early', async () => {
    renderRecovery(phantom)

    // Shares that arrive after the owner closed the dialog do not open it.
    let deliver: (value: typeof offer) => void = () => {}
    h.createRecoveryShares.mockReturnValueOnce(
      new Promise((resolve) => {
        deliver = resolve
      }),
    )
    fireEvent.click(screen.getByRole('button', { name: 'Get recovery shares' }))
    fireEvent.click(await screen.findByRole('button', { name: 'Close' }))
    deliver(offer)
    await waitFor(() => expect(screen.queryByRole('dialog')).toBeNull())
    expect(screen.queryByText('SWREC1-alpha')).toBeNull()

    // The next press makes new ones, after a failed try.
    h.createRecoveryShares.mockRejectedValueOnce(new Error('offline'))
    fireEvent.click(screen.getByRole('button', { name: 'Get recovery shares' }))
    const alert = await screen.findByRole('alert')
    expect(alert.textContent).toContain("Couldn't make the shares. offline")
    h.createRecoveryShares.mockResolvedValueOnce(offer)
    fireEvent.click(screen.getByRole('button', { name: 'Try again' }))
    expect(await screen.findByText('SWREC1-alpha')).toBeDefined()
    expect(h.confirmRecoveryShares).not.toHaveBeenCalled()
  })

  it('ignores a closed request that ends after a new one starts', async () => {
    renderRecovery(phantom)
    const stale = { ...offer, shares: ['SWREC1-stale'] }
    const ask = () => {
      const request = Promise.withResolvers<typeof offer>()
      h.createRecoveryShares.mockReturnValueOnce(request.promise)
      fireEvent.click(
        screen.getByRole('button', { name: 'Get recovery shares' }),
      )
      return request
    }
    const close = async () => {
      fireEvent.click(await screen.findByRole('button', { name: 'Close' }))
      await waitFor(() => expect(screen.queryByRole('dialog')).toBeNull())
    }

    // Two closed requests end, one each way, while a third is pending.
    const failed = ask()
    await close()
    const delivered = ask()
    await close()
    const current = ask()
    await act(async () => {
      failed.reject(new Error('offline'))
      delivered.resolve(stale)
      await Promise.allSettled([failed.promise, delivered.promise])
    })
    expect(screen.queryByRole('alert')).toBeNull()
    expect(screen.queryByText('SWREC1-stale')).toBeNull()

    // The third still delivers its shares.
    current.resolve(offer)
    expect(await screen.findByText('SWREC1-alpha')).toBeDefined()
  })

  it('says that new shares replace the current ones', async () => {
    renderRecovery({ ...phantom, recoverySharesHandedOut: true })
    expect(screen.getByText('Recovery is set up')).toBeDefined()
    h.createRecoveryShares.mockResolvedValueOnce(offer)
    fireEvent.click(screen.getByRole('button', { name: 'Replace shares' }))
    expect(
      await screen.findByText(
        /Your current shares stop working once you confirm/,
      ),
    ).toBeDefined()
  })
})
