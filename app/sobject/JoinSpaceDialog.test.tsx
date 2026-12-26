import {
  cleanup,
  fireEvent,
  render,
  screen,
  waitFor,
} from '@testing-library/react'
import { afterEach, beforeEach, describe, expect, it, vi } from 'vitest'

import { JoinSpaceDialog } from './JoinSpaceDialog.js'
import { SOInviteMessage } from '@s4wave/core/sobject/sobject.pb.js'
import { JoinSpaceViaInviteResult } from '@s4wave/sdk/session/session.pb.js'
import { base58Encode } from '@s4wave/app/provider/spacewave/keypair-utils.js'

const mockLookupInviteCode = vi.hoisted(() => vi.fn())
const mockJoinSpaceViaInvite = vi.hoisted(() => vi.fn())
const mockAccepted = vi.hoisted(() => vi.fn())
const mockUseSessionInfo = vi.hoisted(() => vi.fn())

vi.mock('@aptre/bldr-sdk/hooks/useResource.js', () => ({
  useResourceValue: <T,>(res: { value: T | null }) => res.value,
}))

vi.mock('@s4wave/web/contexts/resource-contexts.js', () => ({
  SessionContext: {
    useContext: () => ({
      value: {
        spacewave: {
          lookupInviteCode: mockLookupInviteCode,
        },
        joinSpaceViaInvite: mockJoinSpaceViaInvite,
      },
      loading: false,
      error: null,
      retry: vi.fn(),
    }),
  },
}))

vi.mock('@s4wave/web/hooks/useSessionInfo.js', () => ({
  useSessionInfo: (...args: unknown[]) => {
    const info: unknown = mockUseSessionInfo(...args)
    return info
  },
}))

vi.mock('@s4wave/web/ui/dialog.js', () => ({
  Dialog: ({
    children,
    open,
    onOpenChange,
  }: {
    children?: React.ReactNode
    open: boolean
    onOpenChange: (open: boolean) => void
  }) =>
    open ? (
      <div>
        {children}
        <button type="button" onClick={() => onOpenChange(false)}>
          Dismiss dialog
        </button>
      </div>
    ) : null,
  DialogContent: ({ children }: { children?: React.ReactNode }) => (
    <div>{children}</div>
  ),
  DialogDescription: ({ children }: { children?: React.ReactNode }) => (
    <div>{children}</div>
  ),
  DialogHeader: ({ children }: { children?: React.ReactNode }) => (
    <div>{children}</div>
  ),
  DialogTitle: ({ children }: { children?: React.ReactNode }) => (
    <div>{children}</div>
  ),
}))

describe('JoinSpaceDialog', () => {
  beforeEach(() => {
    cleanup()
    mockLookupInviteCode.mockReset()
    mockJoinSpaceViaInvite.mockReset()
    mockAccepted.mockReset()
    mockUseSessionInfo.mockReset()
    mockUseSessionInfo.mockReturnValue({ isCloud: true })
    mockLookupInviteCode.mockResolvedValue({
      inviteMessage: {
        inviteId: 'inv-1',
        sharedObjectId: 'so-1',
      },
    })
  })

  afterEach(() => {
    cleanup()
  })

  function renderDialog() {
    render(
      <JoinSpaceDialog
        onAccepted={mockAccepted}
        open={true}
        onOpenChange={() => {}}
        initialCode="abc123"
      />,
    )
    fireEvent.click(screen.getByRole('button', { name: 'Join Space' }))
  }

  it('disables invalid input and labels the invite field', () => {
    render(
      <JoinSpaceDialog
        onAccepted={mockAccepted}
        open={true}
        onOpenChange={() => {}}
      />,
    )

    expect(screen.getByLabelText('Invite code or link')).toBeDefined()
    expect(
      (screen.getByRole('button', { name: 'Join Space' }) as HTMLButtonElement)
        .disabled,
    ).toBe(true)
  })

  it('shows progress, reports an error, and retries the same invite', async () => {
    let rejectLookup: ((error: Error) => void) | undefined
    mockLookupInviteCode
      .mockImplementationOnce(
        () =>
          new Promise((_, reject) => {
            rejectLookup = reject
          }),
      )
      .mockResolvedValueOnce({ inviteMessage: { inviteId: 'inv-2' } })
    mockJoinSpaceViaInvite.mockResolvedValue({
      result: JoinSpaceViaInviteResult.JoinSpaceViaInviteResult_REJECTED,
    })

    renderDialog()
    expect(
      screen.getByRole<HTMLButtonElement>('button', { name: 'Joining…' })
        .disabled,
    ).toBe(true)
    rejectLookup?.(new Error('Invite service unavailable'))

    expect((await screen.findByRole('alert')).textContent).toContain(
      'Invite service unavailable',
    )
    fireEvent.click(screen.getByRole('button', { name: 'Try again' }))

    await waitFor(() => {
      expect(mockLookupInviteCode).toHaveBeenCalledTimes(2)
      expect(screen.getByText('This invite no longer works')).toBeDefined()
    })
  })

  it('says in plain words that a cut-off link is damaged', async () => {
    render(
      <JoinSpaceDialog
        onAccepted={mockAccepted}
        open={true}
        onOpenChange={() => {}}
        initialCode="https://spacewave.app/#/join/3mJr7AoUXx2Wqd"
      />,
    )
    fireEvent.click(screen.getByRole('button', { name: 'Join Space' }))

    expect((await screen.findByRole('alert')).textContent).toContain(
      'This invite link is incomplete or damaged.',
    )
    expect(mockJoinSpaceViaInvite).not.toHaveBeenCalled()
  })

  it('invalidates an in-flight invite lookup when closed and reopened', async () => {
    let resolveLookup: ((value: { inviteMessage: object }) => void) | undefined
    mockLookupInviteCode.mockImplementationOnce(
      () =>
        new Promise((resolve) => {
          resolveLookup = resolve
        }),
    )
    const onOpenChange = vi.fn()
    const { rerender } = render(
      <JoinSpaceDialog
        onAccepted={mockAccepted}
        open={true}
        onOpenChange={onOpenChange}
        initialCode="abc123"
      />,
    )

    fireEvent.click(screen.getByRole('button', { name: 'Join Space' }))
    rerender(
      <JoinSpaceDialog
        onAccepted={mockAccepted}
        open={false}
        onOpenChange={onOpenChange}
      />,
    )
    rerender(
      <JoinSpaceDialog
        onAccepted={mockAccepted}
        open={true}
        onOpenChange={onOpenChange}
      />,
    )
    resolveLookup?.({ inviteMessage: { inviteId: 'stale' } })
    await Promise.resolve()
    await Promise.resolve()

    await waitFor(() => {
      expect(mockJoinSpaceViaInvite).not.toHaveBeenCalled()
      expect(
        (screen.getByLabelText('Invite code or link') as HTMLInputElement)
          .value,
      ).toBe('')
    })
  })

  it('invalidates an in-flight lookup when unmounted', async () => {
    let resolveLookup: ((value: { inviteMessage: object }) => void) | undefined
    mockLookupInviteCode.mockImplementationOnce(
      () =>
        new Promise((resolve) => {
          resolveLookup = resolve
        }),
    )
    const { unmount } = render(
      <JoinSpaceDialog
        onAccepted={mockAccepted}
        open={true}
        onOpenChange={() => {}}
        initialCode="abc123"
      />,
    )

    fireEvent.click(screen.getByRole('button', { name: 'Join Space' }))
    unmount()
    resolveLookup?.({ inviteMessage: { inviteId: 'stale' } })
    await Promise.resolve()
    await Promise.resolve()

    expect(mockJoinSpaceViaInvite).not.toHaveBeenCalled()
  })

  it('ignores an in-flight join result after the dialog closes', async () => {
    let resolveJoin: ((value: object) => void) | undefined
    mockJoinSpaceViaInvite.mockImplementationOnce(
      () =>
        new Promise((resolve) => {
          resolveJoin = resolve
        }),
    )
    const onOpenChange = vi.fn()
    const { rerender } = render(
      <JoinSpaceDialog
        onAccepted={mockAccepted}
        open={true}
        onOpenChange={onOpenChange}
        initialCode="abc123"
      />,
    )

    fireEvent.click(screen.getByRole('button', { name: 'Join Space' }))
    await waitFor(() => expect(mockJoinSpaceViaInvite).toHaveBeenCalledTimes(1))
    fireEvent.click(screen.getByRole('button', { name: 'Dismiss dialog' }))
    rerender(
      <JoinSpaceDialog
        onAccepted={mockAccepted}
        open={true}
        onOpenChange={onOpenChange}
      />,
    )
    resolveJoin?.({
      result: JoinSpaceViaInviteResult.JoinSpaceViaInviteResult_ACCEPTED,
      sharedObjectId: 'stale-space',
    })
    await Promise.resolve()
    await Promise.resolve()

    await waitFor(() => {
      expect(screen.queryByText('You joined the Space')).toBeNull()
      expect(
        (screen.getByLabelText('Invite code or link') as HTMLInputElement)
          .value,
      ).toBe('')
    })
  })

  it('returns to input state when the invite is edited after a failure', async () => {
    mockLookupInviteCode.mockRejectedValueOnce(new Error('Invite expired'))
    renderDialog()

    expect(await screen.findByRole('alert')).toBeDefined()
    const input = screen.getByLabelText('Invite code or link')
    fireEvent.change(input, { target: { value: 'replacement' } })

    expect(screen.queryByRole('alert')).toBeNull()
    expect(input.getAttribute('aria-invalid')).toBe('false')
    fireEvent.click(screen.getByRole('button', { name: 'Join Space' }))

    await waitFor(() => {
      expect(mockLookupInviteCode).toHaveBeenLastCalledWith('replacement')
    })
  })

  it('renders pending owner approval state for cloud mailbox submit', async () => {
    mockJoinSpaceViaInvite.mockResolvedValue({
      result:
        JoinSpaceViaInviteResult.JoinSpaceViaInviteResult_PENDING_OWNER_APPROVAL,
      sharedObjectId: 'so-1',
    })

    renderDialog()

    await waitFor(() => {
      expect(screen.getByText('Waiting for the owner')).toBeDefined()
      expect(mockLookupInviteCode).toHaveBeenCalledWith('abc123')
      expect(
        screen.getByText('Ask the owner to approve you, then check again.'),
      ).toBeDefined()
    })
  })

  it('renders joined state for accepted invite results', async () => {
    mockJoinSpaceViaInvite.mockResolvedValue({
      result: JoinSpaceViaInviteResult.JoinSpaceViaInviteResult_ACCEPTED,
      sharedObjectId: 'so-1',
    })

    renderDialog()

    await waitFor(() => {
      expect(screen.getByText('You joined the Space')).toBeDefined()
    })
    fireEvent.click(screen.getByRole('button', { name: 'Open Space' }))
    expect(mockAccepted).toHaveBeenCalledWith('so-1')
  })

  it('says the owner is offline without a server field on a cloud account', async () => {
    mockJoinSpaceViaInvite.mockResolvedValue({
      result:
        JoinSpaceViaInviteResult.JoinSpaceViaInviteResult_OWNER_MUST_BE_ONLINE,
    })
    renderDialog()

    expect(await screen.findByText('The owner is offline')).toBeDefined()
    expect(screen.queryByLabelText('Server address')).toBeNull()
    fireEvent.click(screen.getByRole('button', { name: 'Try again' }))
    await waitFor(() => expect(mockJoinSpaceViaInvite).toHaveBeenCalledTimes(2))
  })

  it('retries with a corrected address when the server did not answer', async () => {
    // Join through the wrong server.
    mockUseSessionInfo.mockReturnValue({ isCloud: false, peerId: 'peer-1' })
    mockJoinSpaceViaInvite
      .mockResolvedValueOnce({
        result:
          JoinSpaceViaInviteResult.JoinSpaceViaInviteResult_OWNER_MUST_BE_ONLINE,
      })
      .mockResolvedValueOnce({
        result: JoinSpaceViaInviteResult.JoinSpaceViaInviteResult_ACCEPTED,
        sharedObjectId: 'so-1',
      })
    const invite = base58Encode(SOInviteMessage.toBinary({ inviteId: 'inv-1' }))
    render(
      <JoinSpaceDialog
        onAccepted={mockAccepted}
        open={true}
        onOpenChange={() => {}}
        initialCode={`https://spacewave.app/#/join/${invite}`}
      />,
    )
    const server = screen.getByLabelText<HTMLInputElement>('Server address')
    fireEvent.change(server, { target: { value: '10.0.0.1:4101' } })
    fireEvent.click(screen.getByRole('button', { name: 'Join Space' }))

    // The same field stays, holding the address to fix.
    expect(await screen.findByText('The server did not answer')).toBeDefined()
    expect(screen.getByRole('button', { name: 'Try again' })).toBeDefined()
    expect(screen.getByLabelText('Server address')).toBe(server)
    expect([server.value, server.disabled]).toEqual(['10.0.0.1:4101', false])
    expect(server.getAttribute('aria-invalid')).toBe('true')

    fireEvent.change(server, { target: { value: '10.0.0.2:4101' } })
    expect(screen.queryByRole('alert')).toBeNull()
    fireEvent.click(screen.getByRole('button', { name: 'Join Space' }))
    expect(await screen.findByText('You joined the Space')).toBeDefined()
    expect(mockJoinSpaceViaInvite.mock.calls.map((call) => call[2])).toEqual([
      '10.0.0.1:4101',
      '10.0.0.2:4101',
    ])
  })

  it('renders rejected state for rejected invite results', async () => {
    mockJoinSpaceViaInvite.mockResolvedValue({
      result: JoinSpaceViaInviteResult.JoinSpaceViaInviteResult_REJECTED,
      sharedObjectId: 'so-1',
    })

    renderDialog()

    await waitFor(() => {
      expect(screen.getByText('This invite no longer works')).toBeDefined()
      expect(screen.getByText('Ask the owner for a new one.')).toBeDefined()
    })
  })
})
