import { afterEach, describe, expect, it, vi } from 'vitest'
import { cleanup, fireEvent, render, screen } from '@testing-library/react'

import { SessionContext } from '@s4wave/web/contexts/resource-contexts.js'
import { SpaceContainerContext } from '@s4wave/web/contexts/space-container-context.js'
import type { Session } from '@s4wave/sdk/session/session.js'
import {
  SpaceControl,
  type SpaceSharingState,
} from '@s4wave/sdk/space/space.pb.js'
import { toast } from '@s4wave/web/ui/toast.js'

import { SpaceMembersPanel } from './SpaceMembersPanel.js'

vi.mock('@s4wave/web/ui/toaster.js', () => ({
  toast: { info: vi.fn() },
}))

const mockSession = {
  spacewave: {
    removeSpaceMember: vi.fn(),
    processMailboxEntry: vi.fn(),
  },
  removeSpaceParticipants: vi.fn(),
  revokeSpaceInvite: vi.fn(),
  resourceRef: { resourceId: 1, released: false },
  id: 1,
  client: {},
  service: {},
} as unknown as Session

function renderPanel(spaceSharingState: SpaceSharingState) {
  return render(
    <SessionContext.Provider
      resource={{
        value: mockSession,
        loading: false,
        error: null,
        retry: vi.fn(),
      }}
    >
      <SpaceContainerContext.Provider
        spaceId="space-1"
        spaceState={{ ready: true }}
        spaceSharingState={spaceSharingState}
        spaceWorldResource={{
          value: {} as never,
          loading: false,
          error: null,
          retry: vi.fn(),
        }}
        spaceWorld={{} as never}
        navigateToRoot={vi.fn()}
        navigateToObjects={vi.fn()}
        openObjectInNewTab={vi.fn()}
        navigateToSubPath={vi.fn()}
      >
        <SpaceMembersPanel />
      </SpaceContainerContext.Provider>
    </SessionContext.Provider>,
  )
}

describe('SpaceMembersPanel', () => {
  afterEach(() => {
    cleanup()
    vi.clearAllMocks()
  })

  it('renders attested labels for active members and pending requests', () => {
    renderPanel({
      participantInfo: [
        {
          entityId: 'alice',
          accountId: 'acct-alice',
          peerIds: ['peer-alice'],
          role: 2,
        },
      ],
      invites: [
        {
          inviteId: 'invite-1',
          uses: 0,
          maxUses: 1,
          role: 2,
        },
      ],
      mailboxEntries: [
        {
          id: BigInt(7),
          status: 'pending',
          entityId: 'casey',
          accountId: 'acct-casey',
          peerId: 'peer-casey',
          inviteId: 'invite-1',
        },
      ],
    })

    expect(screen.getByText('alice')).toBeDefined()
    expect(screen.getByTestId('space-member-detail').textContent).toBe(
      '1 device',
    )
    expect(screen.queryByText('acct-alice')).toBeNull()
    expect(screen.getByTestId('pending-request-label').textContent).toBe(
      'casey',
    )
    expect(screen.getByText('acct-casey')).toBeDefined()
    expect(screen.getByText('via invite-1')).toBeDefined()
  })

  it('shows an explicit empty pending state when invites exist without requests', () => {
    renderPanel({
      invites: [
        {
          inviteId: 'invite-1',
          uses: 0,
          maxUses: 1,
          role: 2,
        },
      ],
      mailboxEntries: [],
    })

    expect(screen.getByText('Pending Requests')).toBeDefined()
    expect(screen.getByTestId('pending-request-empty').textContent).toBe(
      'No pending requests yet',
    )
  })

  it('lets a voter ask the group to remove a member', async () => {
    vi.mocked(mockSession.spacewave.removeSpaceMember).mockResolvedValue({
      awaitingGroup: true,
    })
    renderPanel({
      canManage: false,
      canVote: true,
      control: SpaceControl.SpaceControl_GROUP,
      participantInfo: [
        {
          entityId: 'alice',
          accountId: 'acct-alice',
          peerIds: ['peer-alice'],
          role: 2,
        },
      ],
    })

    fireEvent.click(screen.getByTestId('space-member-remove'))
    expect(mockSession.spacewave.removeSpaceMember).not.toHaveBeenCalled()
    expect(screen.getByTestId('space-member-confirm').textContent).toContain(
      'Ask the group to remove this member?',
    )
    fireEvent.click(screen.getByTestId('space-member-confirm-remove'))
    await vi.waitFor(() =>
      expect(toast.info).toHaveBeenCalledWith('Asked the group', {
        description: 'alice leaves once enough members agree.',
      }),
    )
    expect(mockSession.spacewave.removeSpaceMember).toHaveBeenCalledWith(
      'space-1',
      'acct-alice',
    )
  })

  it('names each kind of member once and lists the viewer first', () => {
    renderPanel({
      participantInfo: [
        {
          accountId: '01m94pz34eqysb4tq6a5k8n3xf',
          peerIds: ['p1', 'p2'],
          role: 2,
        },
        { peerIds: ['12D3KooWAAAAAAAAwLmetuDw'], role: 3 },
        { peerIds: ['12D3KooWBBBBBBBBswAPozWD'], role: 3, isSelf: true },
        { entityId: 'bob', accountId: 'acct-bob', peerIds: ['p3'], role: 2 },
      ],
    })

    const rows = screen.getAllByTestId('space-member-row')
    const text = (testId: string) =>
      rows.map((r) => r.querySelector(`[data-testid=${testId}]`)?.textContent)
    expect(text('space-member-label')).toEqual([
      '12D3KooWBBBBBBBBswAPozWD (you)',
      '12D3KooWAAAAAAAAwLmetuDw',
      '01m94pz34eqysb4tq6a5k8n3xf',
      'bob',
    ])
    expect(text('space-member-detail')).toEqual([
      'Device without an account',
      'Device without an account',
      'Unnamed account, 2 devices',
      '1 device',
    ])
  })

  it('removes a disputed account by the peers its row shows', async () => {
    vi.mocked(mockSession.removeSpaceParticipants).mockResolvedValue({})
    renderPanel({
      canManage: true,
      participantInfo: [
        {
          accountId: 'acct-claimed',
          accountDisputed: true,
          peerIds: ['peer-claimant'],
          role: 2,
        },
      ],
    })

    expect(screen.getByTestId('space-member-detail').textContent).toBe(
      'Unverified claim to account acct-claimed',
    )
    fireEvent.click(screen.getByTestId('space-member-remove'))
    fireEvent.click(screen.getByTestId('space-member-confirm-remove'))
    await vi.waitFor(() =>
      expect(mockSession.removeSpaceParticipants).toHaveBeenCalledWith(
        'space-1',
        ['peer-claimant'],
      ),
    )
    expect(mockSession.spacewave.removeSpaceMember).not.toHaveBeenCalled()
  })

  it('cancels a removal without writing', () => {
    renderPanel({
      canManage: true,
      participantInfo: [
        {
          entityId: 'alice',
          accountId: 'acct-alice',
          peerIds: ['pa'],
          role: 2,
        },
      ],
    })

    fireEvent.click(screen.getByTestId('space-member-remove'))
    fireEvent.click(screen.getByText('Cancel'))
    expect(screen.queryByTestId('space-member-confirm')).toBeNull()
    expect(mockSession.spacewave.removeSpaceMember).not.toHaveBeenCalled()
  })
})
