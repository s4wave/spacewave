import React from 'react'
import { afterEach, beforeEach, describe, expect, it, vi } from 'vitest'
import {
  cleanup,
  fireEvent,
  render,
  screen,
  waitFor,
} from '@testing-library/react'

import { SessionContext } from '@s4wave/web/contexts/resource-contexts.js'
import { SpaceContainerContext } from '@s4wave/web/contexts/space-container-context.js'
import type { Session } from '@s4wave/sdk/session/session.js'
import {
  SOParticipantAddOutcome,
  SOParticipantRole,
} from '@s4wave/core/sobject/sobject.pb.js'

import { AddUserDialog } from './AddUserDialog.js'

vi.mock('@s4wave/web/ui/dialog.js', () => ({
  Dialog: ({ open, children }: { open: boolean; children: React.ReactNode }) =>
    open ? <div>{children}</div> : null,
  DialogContent: ({ children }: { children: React.ReactNode }) => (
    <div>{children}</div>
  ),
  DialogHeader: ({ children }: { children: React.ReactNode }) => (
    <div>{children}</div>
  ),
  DialogTitle: ({ children }: { children: React.ReactNode }) => (
    <h1>{children}</h1>
  ),
  DialogDescription: ({ children }: { children: React.ReactNode }) => (
    <p>{children}</p>
  ),
}))

vi.mock('@s4wave/web/ui/tabs.js', () => ({
  Tabs: ({ children }: { children: React.ReactNode }) => <div>{children}</div>,
  TabsList: ({ children }: { children: React.ReactNode }) => (
    <div>{children}</div>
  ),
  TabsTrigger: ({ children }: { children: React.ReactNode }) => (
    <button type="button">{children}</button>
  ),
  TabsContent: ({ children }: { children: React.ReactNode }) => (
    <div>{children}</div>
  ),
}))

const mockClipboard = { writeText: vi.fn() }

const mockSession = {
  spacewave: {
    enrollSpaceMember: vi.fn(),
    createSpaceTargetedInvitationByUsername: vi.fn(),
  },
  createSpaceInvite: vi.fn(),
  resourceRef: { resourceId: 1, released: false },
  id: 1,
  client: {},
  service: {},
} as unknown as Session

function renderDialog({ isCloudProvider = true } = {}) {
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
        spaceSharingState={{}}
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
        <AddUserDialog
          open={true}
          onOpenChange={vi.fn()}
          spaceName="Launch Space"
          spaceId="space-1"
          isCloudProvider={isCloudProvider}
          orgId="org-1"
          orgMembers={[
            {
              id: 'm1',
              entityId: 'alice',
              subjectId: 'acct-alice',
              roleId: 'org:owner',
            },
            {
              id: 'm2',
              entityId: 'casey',
              subjectId: 'acct-casey',
              roleId: 'org:member',
            },
          ]}
        />
      </SpaceContainerContext.Provider>
    </SessionContext.Provider>,
  )
}

describe('AddUserDialog', () => {
  beforeEach(() => {
    mockClipboard.writeText.mockReset()
    mockClipboard.writeText.mockResolvedValue(undefined)
  })

  Object.defineProperty(navigator, 'clipboard', {
    value: mockClipboard,
    writable: true,
    configurable: true,
  })

  afterEach(() => {
    cleanup()
    vi.clearAllMocks()
  })

  it('lists org members by name and place in the organization', () => {
    renderDialog()

    expect(screen.getByText('alice')).toBeDefined()
    expect(screen.getByTitle('acct-alice').textContent).toBe('aliceOwner')
    expect(screen.getByPlaceholderText('Search org members…')).toBeDefined()
  })

  it('filters org members by attested label', () => {
    renderDialog()

    fireEvent.change(screen.getByPlaceholderText('Search org members…'), {
      target: { value: 'casey' },
    })

    expect(screen.getByText('casey')).toBeDefined()
    expect(screen.queryByText('alice')).toBeNull()
  })

  it('reports a member raised from reader to writer', async () => {
    vi.mocked(mockSession.spacewave.enrollSpaceMember).mockResolvedValue({
      results: [
        {
          peerId: 'peer-casey',
          outcome: SOParticipantAddOutcome.SOParticipantAddOutcome_RAISED,
          participantRole: SOParticipantRole.SOParticipantRole_WRITER,
        },
      ],
    })
    renderDialog()

    const row = screen.getByText('casey').closest('button')
    if (!row) throw new Error('casey row is not a button')
    fireEvent.click(row)

    await waitFor(() => {
      expect(screen.getByText('casey is now a writer')).toBeDefined()
    })
  })

  it('offers exact username invite without search discovery', () => {
    renderDialog()

    expect(screen.getByText('Org members')).toBeDefined()
    expect(screen.getByText('Code')).toBeDefined()
    expect(screen.getByText('Username')).toBeDefined()
    expect(screen.getByText('Link')).toBeDefined()
    expect(
      screen
        .getByText('Username')
        .compareDocumentPosition(screen.getByText('Code')) &
        Node.DOCUMENT_POSITION_FOLLOWING,
    ).toBeTruthy()
    expect(screen.queryByText('Search all users')).toBeNull()
  })

  it('creates a targeted username invite', () => {
    renderDialog()

    fireEvent.change(screen.getByLabelText('Spacewave username'), {
      target: { value: 'casey' },
    })
    fireEvent.click(screen.getByText('Send'))

    expect(
      mockSession.spacewave.createSpaceTargetedInvitationByUsername,
    ).toHaveBeenCalledWith('casey', 'space-1', 'reader')
  })

  it('locks the username while it sends and marks only that one sent', async () => {
    const sent = Promise.withResolvers<void>()
    vi.mocked(
      mockSession.spacewave.createSpaceTargetedInvitationByUsername,
    ).mockReturnValueOnce(sent.promise as never)
    renderDialog()
    const username =
      screen.getByLabelText<HTMLInputElement>('Spacewave username')
    fireEvent.change(username, { target: { value: 'alice' } })
    fireEvent.click(screen.getByRole('button', { name: 'Send' }))
    expect(username.disabled).toBe(true)

    sent.resolve()
    const button = await screen.findByRole<HTMLButtonElement>('button', {
      name: 'Sent',
    })
    expect([username.disabled, button.disabled]).toEqual([false, true])

    // Another name can be sent at once.
    fireEvent.change(username, { target: { value: 'bob' } })
    expect(
      screen.getByRole<HTMLButtonElement>('button', { name: 'Send' }).disabled,
    ).toBe(false)
  })

  it('invites with the chosen access and drops an invite of another', async () => {
    // A person who changes nothing creates a link that can only view.
    const createSpaceInvite = vi.fn().mockResolvedValue({ inviteMessage: {} })
    mockSession.createSpaceInvite = createSpaceInvite
    renderDialog({ isCloudProvider: false })
    expect(
      screen
        .getByRole('radio', { name: 'Can view' })
        .getAttribute('aria-checked'),
    ).toBe('true')
    fireEvent.click(screen.getByRole('button', { name: 'Create link' }))
    expect(
      await screen.findByText(
        'One person can use it to view, for 24 hours. Remove it sooner in Members.',
      ),
    ).toBeDefined()
    expect(createSpaceInvite).toHaveBeenCalledWith({
      spaceId: 'space-1',
      role: SOParticipantRole.SOParticipantRole_READER,
      maxUses: 1,
      expiresAt: expect.any(Date),
    })

    // Choosing edit takes the view link away.
    fireEvent.click(screen.getByRole('radio', { name: 'Can edit' }))
    fireEvent.click(screen.getByRole('button', { name: 'Create link' }))
    await screen.findByText(/^One person can use it to edit/)
    expect(createSpaceInvite).toHaveBeenLastCalledWith(
      expect.objectContaining({
        role: SOParticipantRole.SOParticipantRole_WRITER,
      }),
    )
  })

  it('creates a link with the chosen limits and drops one of others', async () => {
    // Raise both limits.
    const createSpaceInvite = vi.fn().mockResolvedValue({ inviteMessage: {} })
    mockSession.createSpaceInvite = createSpaceInvite
    renderDialog({ isCloudProvider: false })
    const maxUses = screen.getByLabelText<HTMLInputElement>('Max uses')
    const expires = screen.getByLabelText<HTMLSelectElement>('Expires after')
    expect([maxUses.value, expires.value]).toEqual(['1', '24'])
    fireEvent.change(maxUses, { target: { value: '5' } })
    fireEvent.change(expires, { target: { value: '168' } })

    // The link carries them, and the text says so.
    const before = Date.now()
    fireEvent.click(screen.getByRole('button', { name: 'Create link' }))
    expect(
      await screen.findByText(
        'Up to 5 people can use it to view, for 7 days. Remove it sooner in Members.',
      ),
    ).toBeDefined()
    const request = createSpaceInvite.mock.calls[0]?.[0] as {
      maxUses: number
      expiresAt: Date
    }
    expect(request.maxUses).toBe(5)
    const lifetime = request.expiresAt.getTime() - before
    expect(Math.round(lifetime / 3_600_000)).toBe(168)

    // Another limit takes the link away.
    fireEvent.change(maxUses, { target: { value: '6' } })
    expect(screen.getByRole('button', { name: 'Create link' })).toBeDefined()
  })

  it('creates a link without limits', async () => {
    const createSpaceInvite = vi.fn().mockResolvedValue({ inviteMessage: {} })
    mockSession.createSpaceInvite = createSpaceInvite
    renderDialog({ isCloudProvider: false })
    fireEvent.change(screen.getByLabelText('Max uses'), {
      target: { value: '' },
    })
    fireEvent.change(screen.getByLabelText('Expires after'), {
      target: { value: '0' },
    })
    fireEvent.click(screen.getByRole('button', { name: 'Create link' }))
    expect(
      await screen.findByText(
        'Anyone can use it to view, until you remove it in Members.',
      ),
    ).toBeDefined()
    expect(createSpaceInvite).toHaveBeenCalledWith(
      expect.objectContaining({ maxUses: 0, expiresAt: undefined }),
    )
  })

  it.each(['-1', '1.5', 'two', '4294967296'])(
    'refuses %s as the number of uses',
    (typed) => {
      renderDialog({ isCloudProvider: false })
      const maxUses = screen.getByLabelText('Max uses')
      fireEvent.change(maxUses, { target: { value: typed } })
      expect(maxUses.getAttribute('aria-invalid')).toBe('true')
      expect(
        screen.getByRole<HTMLButtonElement>('button', {
          name: 'Create link',
        }).disabled,
      ).toBe(true)
    },
  )

  it('selects the text when the browser refuses to copy it', async () => {
    mockSession.createSpaceInvite = vi.fn().mockResolvedValue({
      shortCode: 'ABC123',
      inviteMessage: {},
    }) as never
    mockClipboard.writeText.mockRejectedValue(new Error('denied'))
    renderDialog()

    fireEvent.click(screen.getByRole('button', { name: 'Create code' }))
    await screen.findByRole('button', { name: 'Copy invite code' })
    fireEvent.click(screen.getByRole('button', { name: 'Copy invite code' }))

    expect(await screen.findByRole('alert')).toBeDefined()
    expect(screen.getByRole('alert').textContent).toBe(
      "Couldn't copy. The text is selected, so you can copy it yourself.",
    )
    const code = screen.getByLabelText<HTMLInputElement>('Invite code')
    expect(document.activeElement).toBe(code)
    expect(
      code.value.slice(code.selectionStart ?? 0, code.selectionEnd ?? 0),
    ).toBe('ABC123')
    expect(screen.queryByText('Copied')).toBeNull()

    fireEvent.click(screen.getByRole('button', { name: 'Copy invite link' }))
    await waitFor(() =>
      expect(mockClipboard.writeText).toHaveBeenCalledTimes(2),
    )
    expect(screen.queryByText('Copied')).toBeNull()
  })

  it('keeps the latest copy result and ignores completion after unmount', async () => {
    mockSession.createSpaceInvite = vi.fn().mockResolvedValue({
      shortCode: 'ABC123',
      inviteMessage: {},
    }) as never
    let rejectFirst: ((error: Error) => void) | undefined
    mockClipboard.writeText
      .mockImplementationOnce(
        () =>
          new Promise<void>((_, reject) => {
            rejectFirst = reject
          }),
      )
      .mockResolvedValueOnce(undefined)
    const { unmount } = renderDialog()

    fireEvent.click(screen.getByRole('button', { name: 'Create code' }))
    await screen.findByRole('button', { name: 'Copy invite code' })
    const copyLink = screen.getByRole('button', { name: 'Copy invite link' })
    fireEvent.click(copyLink)
    fireEvent.click(copyLink)
    await waitFor(() =>
      expect(screen.getAllByText('Copied').length).toBeGreaterThan(0),
    )
    rejectFirst?.(new Error('stale denied'))
    await Promise.resolve()
    await Promise.resolve()
    expect(screen.queryByRole('alert')).toBeNull()

    let resolveUnmounted: (() => void) | undefined
    mockClipboard.writeText.mockImplementationOnce(
      () =>
        new Promise<void>((resolve) => {
          resolveUnmounted = resolve
        }),
    )
    fireEvent.click(screen.getAllByText('Copied')[0]!.closest('button')!)
    unmount()
    resolveUnmounted?.()
    await Promise.resolve()
    await Promise.resolve()
  })

  it('hides username and code invites for local provider sessions', () => {
    renderDialog({ isCloudProvider: false })

    expect(screen.getByText('Org members')).toBeDefined()
    expect(screen.getByText('Link')).toBeDefined()
    expect(screen.queryByText('Code')).toBeNull()
    expect(screen.queryByText('Username')).toBeNull()
    expect(screen.queryByText('Spacewave username')).toBeNull()
    expect(screen.queryByText('Send')).toBeNull()
  })
})
