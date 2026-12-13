import { afterEach, describe, expect, it, vi } from 'vitest'
import {
  act,
  cleanup,
  fireEvent,
  render,
  screen,
  within,
} from '@testing-library/react'

import {
  SOConfigChangeType,
  SOParticipantRole,
  type SOConfigChangeState,
  type SOSyncPeer,
} from '@s4wave/core/sobject/sobject.pb.js'
import {
  SpaceSequencer,
  type SpaceSharingState,
} from '@s4wave/sdk/space/space.pb.js'
import type { EngineWorldState } from '@s4wave/sdk/world/engine-state.js'
import { SpaceContainerContext } from '@s4wave/web/contexts/space-container-context.js'
import { toast } from '@s4wave/web/ui/toast.js'

import { SpaceSyncSection } from './SpaceSyncSection.js'

const h = vi.hoisted(() => {
  const listeners = new Set<() => void>()
  // details is the technical details choice, which the Details section of
  // the settings page sets and this section only reads.
  const details = {
    shown: false,
    subscribe(listener: () => void) {
      listeners.add(listener)
      return () => listeners.delete(listener)
    },
    set(shown: boolean) {
      details.shown = shown
      for (const listener of listeners) listener()
    },
  }
  return {
    setSpaceSequencer: vi.fn().mockResolvedValue({ changed: true }),
    retryConfigChange: vi.fn().mockResolvedValue({}),
    unorderedCount: 0,
    syncPeers: [] as SOSyncPeer[],
    // healthRead is false while the health watch has sent nothing yet.
    healthRead: true,
    configChange: undefined as SOConfigChangeState | undefined,
    details,
  }
})

vi.mock('@aptre/bldr-react', () => ({
  useWatchStateRpc: () =>
    h.healthRead
      ? {
          health: {
            unorderedCount: h.unorderedCount,
            syncPeers: h.syncPeers,
            configChange: h.configChange,
          },
        }
      : null,
}))

vi.mock('@s4wave/web/contexts/resource-contexts.js', () => ({
  SessionContext: {
    useContext: () => ({
      value: {
        spacewave: { retrySharedObjectConfigChange: h.retryConfigChange },
      },
    }),
  },
  SpaceContext: {
    useContext: () => ({
      value: { setSpaceSequencer: h.setSpaceSequencer },
    }),
  },
}))

vi.mock('./useShowTechnicalDetails.js', async () => {
  const { useSyncExternalStore } = await import('react')
  return {
    useShowTechnicalDetails: () => [
      useSyncExternalStore(h.details.subscribe, () => h.details.shown),
      h.details.set,
    ],
  }
})

vi.mock('@s4wave/web/ui/toast.js', () => ({
  toast: { error: vi.fn(), info: vi.fn() },
}))

describe('SpaceSyncSection', () => {
  const otherPeer = '12D3KooWOther'

  function renderSection(state: SpaceSharingState) {
    return render(section(state))
  }

  function section(state: SpaceSharingState) {
    return (
      <SpaceContainerContext.Provider
        spaceId="test-space"
        spaceState={{ ready: true }}
        spaceSharingState={state}
        spaceWorldResource={{
          value: null,
          loading: true,
          error: null,
          retry: vi.fn(),
        }}
        spaceWorld={{} as EngineWorldState}
        navigateToRoot={vi.fn()}
        navigateToObjects={vi.fn()}
        openObjectInNewTab={vi.fn()}
        navigateToSubPath={vi.fn()}
      >
        <SpaceSyncSection />
      </SpaceContainerContext.Provider>
    )
  }

  afterEach(() => {
    cleanup()
    vi.clearAllMocks()
    h.unorderedCount = 0
    h.syncPeers = []
    h.healthRead = true
    h.configChange = undefined
    h.details.set(false)
  })

  // showTechnicalDetails turns the choice on, as the Details section does.
  function showTechnicalDetails() {
    act(() => h.details.set(true))
  }

  it('lets an owner of a cloud Space choose Spacewave Cloud', () => {
    renderSection({
      canManage: true,
      sequencer: SpaceSequencer.SpaceSequencer_MERGE,
      sequencerChoices: [
        SpaceSequencer.SpaceSequencer_MERGE,
        SpaceSequencer.SpaceSequencer_PROVIDER,
      ],
    })

    expect(
      screen.getByText('Edits take turns through Spacewave Cloud.'),
    ).toBeDefined()
    fireEvent.click(screen.getByRole('radio', { name: /One order/ }))
    expect(h.setSpaceSequencer).toHaveBeenCalledWith(
      SpaceSequencer.SpaceSequencer_PROVIDER,
    )
  })

  it('keeps a choice selected until the watched state shows it', async () => {
    let resolve = (_: { changed: boolean }) => {}
    h.setSpaceSequencer.mockReturnValueOnce(
      new Promise((r) => {
        resolve = r
      }),
    )
    const merge: SpaceSharingState = {
      canManage: true,
      sequencer: SpaceSequencer.SpaceSequencer_MERGE,
      sequencerChoices: [
        SpaceSequencer.SpaceSequencer_MERGE,
        SpaceSequencer.SpaceSequencer_PROVIDER,
      ],
    }
    const { rerender } = renderSection(merge)

    const oneOrder = screen.getByRole('radio', { name: /One order/ })
    fireEvent.click(oneOrder)
    expect(oneOrder.getAttribute('aria-checked')).toBe('true')
    expect(screen.getByRole('status').textContent).toBe(
      'Switching to One order…',
    )

    await act(async () => resolve({ changed: true }))
    expect(screen.getByRole('status').textContent).toBe(
      'Switching to One order…',
    )

    rerender(
      section({ ...merge, sequencer: SpaceSequencer.SpaceSequencer_PROVIDER }),
    )
    expect(screen.queryByRole('status')).toBeNull()
    expect(
      screen.getByText('Spacewave Cloud puts every edit in order.'),
    ).toBeDefined()
  })

  it('returns to the watched choice when the change fails', async () => {
    h.setSpaceSequencer.mockRejectedValueOnce(new Error('offline'))
    renderSection({
      canManage: true,
      sequencer: SpaceSequencer.SpaceSequencer_MERGE,
      sequencerChoices: [
        SpaceSequencer.SpaceSequencer_MERGE,
        SpaceSequencer.SpaceSequencer_PROVIDER,
      ],
    })

    await act(async () =>
      fireEvent.click(screen.getByRole('radio', { name: /One order/ })),
    )
    expect(
      screen.getByRole('radio', { name: /Merge/ }).getAttribute('aria-checked'),
    ).toBe('true')
    expect(screen.queryByRole('status')).toBeNull()
    expect(toast.error).toHaveBeenCalled()
  })

  it('shows the choice without letting a writer change it', () => {
    renderSection({
      canManage: false,
      sequencer: SpaceSequencer.SpaceSequencer_PROVIDER,
      sequencerChoices: [],
    })

    const merge = screen.getByRole('radio', { name: /Merge/ })
    expect((merge as HTMLButtonElement).disabled).toBe(true)
    expect(
      screen.getByText('Spacewave Cloud puts every edit in order.'),
    ).toBeDefined()
  })

  it('names the main device and replaces it when lost', () => {
    h.unorderedCount = 3
    renderSection({
      canManage: true,
      sequencer: SpaceSequencer.SpaceSequencer_OTHER_DEVICE,
      sequencerPeerId: otherPeer,
      sequencerChoices: [
        SpaceSequencer.SpaceSequencer_MERGE,
        SpaceSequencer.SpaceSequencer_THIS_DEVICE,
      ],
      participantInfo: [
        {
          entityId: 'alice',
          peerIds: [otherPeer],
          role: SOParticipantRole.SOParticipantRole_OWNER,
        },
      ],
    })

    expect(
      screen.getByText("alice's device puts every edit in order."),
    ).toBeDefined()
    expect(
      screen.getByText('3 edits are waiting to be put in order.'),
    ).toBeDefined()
    fireEvent.click(screen.getByRole('button', { name: /main device is lost/ }))
    expect(
      screen.getByText(/If the lost device comes back, it no longer decides/),
    ).toBeDefined()
    fireEvent.click(screen.getByRole('button', { name: 'Replace main device' }))
    expect(h.setSpaceSequencer).toHaveBeenCalledWith(
      SpaceSequencer.SpaceSequencer_THIS_DEVICE,
    )
  })

  it('shows the sequencer peer ID in technical details', () => {
    renderSection({
      canManage: true,
      sequencer: SpaceSequencer.SpaceSequencer_OTHER_DEVICE,
      sequencerPeerId: otherPeer,
    })

    expect(screen.queryByTitle(otherPeer)).toBeNull()
    showTechnicalDetails()
    expect(screen.getByTitle(otherPeer)).toBeDefined()
  })

  it('lists each synced device with its connection state', () => {
    const lostPeer = '12D3KooWLost'
    h.syncPeers = [
      { peerId: otherPeer, connected: true, since: new Date() },
      {
        peerId: lostPeer,
        connected: false,
        since: new Date(),
        error: 'stream reset',
      },
    ]
    renderSection({
      sequencer: SpaceSequencer.SpaceSequencer_MERGE,
      participantInfo: [{ isSelf: true, peerIds: [otherPeer] }],
    })

    const list = screen.getByRole('list', { name: 'Other devices' })
    const rows = within(list).getAllByRole('listitem')
    expect(within(rows[0]).getByText('Your other device')).toBeDefined()
    expect(within(rows[0]).getByText(/^Connected since /)).toBeDefined()
    expect(within(rows[1]).getByText('Unknown device')).toBeDefined()
    expect(within(rows[1]).getByText(/^Disconnected since /)).toBeDefined()
    expect(screen.queryByText(/stream reset/)).toBeNull()
    expect(screen.queryByTitle(lostPeer)).toBeNull()
    showTechnicalDetails()
    expect(screen.getByTitle(lostPeer)).toBeDefined()
    expect(screen.getByText(/stream reset/)).toBeDefined()
  })

  it('says when no other device has synced', () => {
    renderSection({ sequencer: SpaceSequencer.SpaceSequencer_MERGE })

    expect(
      screen.getByText('No other device has synced since this device started.'),
    ).toBeDefined()
  })

  it('names the wait until the device list arrives', () => {
    h.healthRead = false
    renderSection({ sequencer: SpaceSequencer.SpaceSequencer_MERGE })

    expect(screen.getByText('Other devices')).toBeDefined()
    expect(screen.getByText('Reading devices')).toBeDefined()
    expect(
      screen.queryByText(
        'No other device has synced since this device started.',
      ),
    ).toBeNull()
  })

  it('names a sharing change that waits for uploads', () => {
    h.configChange = {
      changeType: SOConfigChangeType.SO_CONFIG_CHANGE_TYPE_ADD_PARTICIPANT,
      state: { case: 'uploads', value: {} },
    }
    renderSection({ sequencer: SpaceSequencer.SpaceSequencer_MERGE })

    expect(
      screen.getByText(
        "Adding a member waits for this device's edits to upload",
      ),
    ).toBeDefined()
    expect(screen.queryByRole('button', { name: /Retry now/ })).toBeNull()
  })

  it('retries a stuck sharing change at once', () => {
    h.configChange = {
      changeType: SOConfigChangeType.SO_CONFIG_CHANGE_TYPE_ADD_INVITE,
      state: {
        case: 'retrying',
        value: { error: 'unauthorized', failingSince: new Date() },
      },
    }
    renderSection({ sequencer: SpaceSequencer.SpaceSequencer_MERGE })

    expect(
      screen.getByText('Creating an invite is not confirmed yet'),
    ).toBeDefined()
    expect(screen.queryByText(/unauthorized/)).toBeNull()
    fireEvent.click(screen.getByRole('button', { name: /Retry now/ }))
    expect(h.retryConfigChange).toHaveBeenCalledWith('test-space')
    showTechnicalDetails()
    expect(screen.getByText('Last error: unauthorized')).toBeDefined()
  })
})
