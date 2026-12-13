import { useState } from 'react'
import { afterEach, describe, expect, it, vi } from 'vitest'
import { cleanup, fireEvent, render, screen } from '@testing-library/react'

import {
  SpaceControl,
  type QuorumHealthState,
  type SpaceSharingState,
} from '@s4wave/sdk/space/space.pb.js'
import type { EngineWorldState } from '@s4wave/sdk/world/engine-state.js'
import { SpaceContainerContext } from '@s4wave/web/contexts/space-container-context.js'
import { toast } from '@s4wave/web/ui/toast.js'

import { SpaceQuorumBanner } from './SpaceQuorumBanner.js'
import { SpaceRecoverySection } from './SpaceRecoverySection.js'

const h = vi.hoisted(() => ({
  executeQuorumRecovery: vi.fn(),
}))

vi.mock('@s4wave/web/contexts/resource-contexts.js', () => ({
  SpaceContext: {
    useContext: () => ({
      value: {
        executeQuorumRecovery: h.executeQuorumRecovery,
      },
    }),
  },
}))

vi.mock('@s4wave/web/state/persist-store.js', async (importOriginal) => ({
  ...(await importOriginal<
    typeof import('@s4wave/web/state/persist-store.js')
  >()),
  useStateAtom: <T,>(_atom: unknown, _key: string, initial: T) =>
    useState<T>(initial),
}))

vi.mock('@s4wave/web/ui/toast.js', () => ({
  toast: { error: vi.fn(), info: vi.fn() },
}))

// JourneyHarness mounts the non-blocking Space shell banner, a local note
// editor confirming writes stay unblocked during degraded quorum, and the
// Space Settings -> Recovery section.
function JourneyHarness() {
  const [settingsOpen, setSettingsOpen] = useState(false)
  const [localNote, setLocalNote] = useState('')
  const [quorumHealth, setQuorumHealth] = useState<QuorumHealthState>({
    control: SpaceControl.SpaceControl_GROUP,
    quorumUp: false,
    degraded: true,
    localWritesEnabled: true,
    totalWeight: 2n,
    quorumWeight: 2n,
    reachableWeight: 1n,
    hasRecoveryEnvelope: true,
    recoveryEnvelopeId: 'env-2of3',
    sharesNeeded: 2,
    totalShares: 3,
    unreachableVoterPeerIds: ['peer-lost-device'],
  })

  const sharingState: SpaceSharingState = {
    control: quorumHealth.control,
    canManage: quorumHealth.quorumUp,
    canVote: true,
    canSetControl: quorumHealth.quorumUp,
    participantInfo: [{ entityId: 'bob', peerIds: ['peer-lost-device'] }],
  }

  return (
    <SpaceContainerContext.Provider
      spaceId="test-space"
      spaceState={{ ready: true }}
      spaceSharingState={sharingState}
      quorumHealthState={quorumHealth}
      onOpenRecovery={() => setSettingsOpen(true)}
      spaceWorldResource={{
        value: null,
        loading: false,
        error: null,
        retry: vi.fn(),
      }}
      spaceWorld={{} as EngineWorldState}
      navigateToRoot={vi.fn()}
      navigateToObjects={vi.fn()}
      openObjectInNewTab={vi.fn()}
      navigateToSubPath={vi.fn()}
    >
      <SpaceQuorumBanner />
      <label htmlFor="local-note-editor">Local Note</label>
      <textarea
        id="local-note-editor"
        value={localNote}
        onChange={(e) => setLocalNote(e.target.value)}
      />
      {settingsOpen && <SpaceRecoverySection />}
      <button
        type="button"
        onClick={() =>
          setQuorumHealth({
            ...quorumHealth,
            control: SpaceControl.SpaceControl_OWNER,
            quorumUp: true,
            degraded: false,
            unreachableVoterPeerIds: [],
          })
        }
      >
        Simulate WatchQuorumHealth Recovered
      </button>
    </SpaceContainerContext.Provider>
  )
}

describe('SpaceQuorumRecovery journey', () => {
  afterEach(() => {
    cleanup()
    vi.clearAllMocks()
    localStorage.clear()
    sessionStorage.clear()
  })

  it('keeps local edits unblocked while degraded, recovers with threshold shares, and persists zero secrets', async () => {
    h.executeQuorumRecovery
      .mockResolvedValueOnce({
        recovered: false,
        sharesAvailable: 1,
        sharesNeeded: 2,
      })
      .mockResolvedValueOnce({
        recovered: true,
        sharesAvailable: 2,
        sharesNeeded: 2,
        configChainSeqno: 4n,
      })

    render(<JourneyHarness />)

    // 1. Degraded-quorum banner is visible and non-blocking.
    const banner = screen.getByTestId('space-quorum-banner')
    expect(banner.getAttribute('role')).toBe('status')
    expect(banner.getAttribute('data-tone')).toBe('warning')
    expect(banner.textContent).toContain("Changes can't be approved right now.")
    expect(banner.textContent).toContain(
      'Only 1 of the 2 votes a change needs is reachable.',
    )
    expect(banner.textContent).toContain('You can keep editing.')
    expect(banner.textContent).not.toMatch(/quorum|checkpoint/i)

    // 2. Local data edit succeeds while quorum is degraded.
    const editor = screen.getByLabelText('Local Note') as HTMLTextAreaElement
    fireEvent.change(editor, { target: { value: 'Saved while offline' } })
    expect(editor.value).toBe('Saved while offline')

    // 3. Banner links directly to Space Settings -> Recovery.
    fireEvent.click(screen.getByRole('button', { name: 'Open recovery' }))
    expect(screen.getByRole('heading', { name: 'Recovery' })).toBeDefined()

    // 4. Open recovery wizard and submit 1 share (below threshold).
    expect(
      screen.getByText("Changes can't be approved right now"),
    ).toBeDefined()
    fireEvent.click(screen.getByRole('button', { name: 'Recover Space' }))
    // The lost device reads by its member's name, its peer ID held back.
    expect(screen.getByText("bob's device")).toBeDefined()
    expect(screen.queryByText('peer-lost-device')).toBeNull()
    const share1 = screen.getByLabelText('Recovery share 1') as HTMLInputElement
    const share2 = screen.getByLabelText('Recovery share 2') as HTMLInputElement
    fireEvent.change(share1, { target: { value: 'SWREC1-share-alpha' } })
    fireEvent.click(screen.getByRole('button', { name: 'Recover Space' }))

    await vi.waitFor(() =>
      expect(screen.getByRole('alert').textContent).toBe(
        '1 of 2 shares accepted. Enter another share to finish.',
      ),
    )

    // 5. Enter second threshold share and complete recovery removing lost device.
    fireEvent.change(share2, { target: { value: 'SWREC1-share-beta' } })
    fireEvent.click(screen.getByRole('button', { name: 'Recover Space' }))

    await vi.waitFor(() => {
      expect(h.executeQuorumRecovery).toHaveBeenLastCalledWith({
        shares: ['SWREC1-share-alpha', 'SWREC1-share-beta'],
        removePeerIds: ['peer-lost-device'],
        targetControl: SpaceControl.SpaceControl_OWNER,
      })
      expect(screen.queryByRole('dialog')).toBeNull()
    })
    expect(toast.info).toHaveBeenCalledWith(
      'Space recovered',
      expect.any(Object),
    )

    // 6. Verify zero secrets were persisted in browser storage.
    expect(localStorage.length).toBe(0)
    expect(sessionStorage.length).toBe(0)

    // 7. When WatchQuorumHealth streams recovered state, banner disappears.
    fireEvent.click(
      screen.getByRole('button', {
        name: 'Simulate WatchQuorumHealth Recovered',
      }),
    )
    expect(screen.queryByTestId('space-quorum-banner')).toBeNull()
    expect(screen.getByText('Recovery is set up')).toBeDefined()
    expect(
      screen.getByText(
        'If a device is lost for good, any 2 of your 3 recovery shares bring back control.',
      ),
    ).toBeDefined()
  })

  it('names the failed recovery before the error', async () => {
    h.executeQuorumRecovery.mockRejectedValueOnce(new Error('bad share'))
    render(<JourneyHarness />)

    fireEvent.click(screen.getByRole('button', { name: 'Open recovery' }))
    fireEvent.click(screen.getByRole('button', { name: 'Recover Space' }))
    fireEvent.change(screen.getByLabelText('Recovery share 1'), {
      target: { value: 'SWREC1-share-alpha' },
    })
    fireEvent.click(screen.getByRole('button', { name: 'Recover Space' }))

    await vi.waitFor(() => {
      const notice = screen.getByTestId('space-recovery-error')
      expect(notice.getAttribute('role')).toBe('alert')
      expect(notice.textContent).toBe("Couldn't recover the Space. bad share")
    })
  })

  it('asks for a share before trying to recover', () => {
    render(<JourneyHarness />)

    fireEvent.click(screen.getByRole('button', { name: 'Open recovery' }))
    fireEvent.click(screen.getByRole('button', { name: 'Recover Space' }))
    fireEvent.click(screen.getByRole('button', { name: 'Recover Space' }))

    expect(screen.getByTestId('space-recovery-error').textContent).toBe(
      'Enter at least one recovery share.',
    )
    expect(h.executeQuorumRecovery).not.toHaveBeenCalled()
  })
})
