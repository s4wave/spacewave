import React from 'react'
import { describe, it, expect, vi, afterEach, beforeEach } from 'vitest'
import {
  act,
  cleanup,
  fireEvent,
  render,
  screen,
  waitFor,
} from '@testing-library/react'
import type { Resource } from '@aptre/bldr-sdk/hooks/useResource.js'
import type { Account } from '@s4wave/sdk/account/account.js'

import { SessionsSection } from './SessionsSection.js'

const { mockAuthConfirmDialog } = vi.hoisted(() => ({
  mockAuthConfirmDialog: vi.fn(),
}))

vi.mock('@aptre/bldr-sdk/hooks/useStreamingResource.js', () => ({
  useStreamingResource: vi.fn(),
}))
vi.mock('@aptre/bldr-sdk/hooks/useResource.js', () => ({
  useResourceValue: (resource: { value: unknown }) => resource.value,
}))
vi.mock('@s4wave/web/contexts/resource-contexts.js', () => ({
  SessionContext: {
    useContext: () => mockSessionResource,
  },
  useSessionNavigate: () => mockNavigate,
}))
vi.mock('@s4wave/web/ui/CollapsibleSection.js', () => ({
  CollapsibleSection: ({
    title,
    badge,
    children,
  }: {
    title: string
    badge?: React.ReactNode
    children: React.ReactNode
  }) => (
    <section>
      <h2>{title}</h2>
      {badge}
      {children}
    </section>
  ),
}))
vi.mock('./AuthConfirmDialog.js', () => ({
  buildEntityCredential: (credential: {
    type: 'password'
    password: string
  }) => ({
    credential: { case: 'password', value: credential.password },
  }),
  AuthConfirmDialog: ({
    open,
    onOpenChange,
    onConfirm,
  }: {
    open: boolean
    onOpenChange: (open: boolean) => void
    title: string
    description: string
    confirmLabel?: React.ReactNode
    intent: unknown
    onConfirm: (credential: {
      type: 'password'
      password: string
    }) => Promise<void>
    account?: unknown
  }) => {
    mockAuthConfirmDialog({ open })
    return open ? (
      <button
        type="button"
        onClick={() => {
          void (async () => {
            await onConfirm({ type: 'password', password: 'secret' })
            onOpenChange(false)
          })()
        }}
      >
        Confirm Session Revoke
      </button>
    ) : null
  },
}))

import { useStreamingResource } from '@aptre/bldr-sdk/hooks/useStreamingResource.js'
import { AccountSessionKind } from '@s4wave/sdk/account/account.pb.js'

const mockNavigate = vi.fn()
const mockSession = {}
const mockAccountValue = {
  revokeSession: vi.fn().mockResolvedValue(undefined),
}
const mockSessionResource = {
  value: mockSession,
  loading: false,
  error: null,
  retry: vi.fn(),
}
const mockAccountResource = {
  value: mockAccountValue as unknown as Account,
  loading: false,
  error: null,
  retry: vi.fn(),
} satisfies Resource<Account>

const mockUseStreamingResource = useStreamingResource as ReturnType<
  typeof vi.fn
>

function sessionsResult(value: unknown, loading = false) {
  return {
    value,
    loading,
    error: null,
    retry: vi.fn(),
  }
}

describe('SessionsSection', () => {
  beforeEach(() => {
    mockNavigate.mockClear()
    mockAccountValue.revokeSession.mockClear()
    mockAuthConfirmDialog.mockClear()
    mockUseStreamingResource.mockReturnValue(sessionsResult(null, true))
  })

  afterEach(() => {
    cleanup()
    vi.restoreAllMocks()
  })

  it('renders the section heading', () => {
    mockUseStreamingResource.mockReturnValue(sessionsResult({ sessions: [] }))
    render(<SessionsSection account={mockAccountResource} isLocal={false} />)
    expect(screen.getByText('Devices')).toBeDefined()
  })

  it('renders the empty local state with link action', () => {
    mockUseStreamingResource.mockReturnValue(sessionsResult({ sessions: [] }))
    render(<SessionsSection account={mockAccountResource} isLocal />)

    expect(screen.getByText('No other devices yet.')).toBeDefined()

    fireEvent.click(screen.getByText('Link a device'))
    expect(mockNavigate).toHaveBeenCalledWith({
      path: 'setup/link-device',
    })
  })

  it('renders the empty cloud state once the sessions watch resolves', () => {
    mockUseStreamingResource.mockReturnValue(sessionsResult({ sessions: [] }))
    render(<SessionsSection account={mockAccountResource} isLocal={false} />)

    expect(screen.getByText('No other devices yet.')).toBeDefined()
    expect(screen.queryByText('Loading sessions...')).toBeNull()
  })

  it('renders owner-exposed platform and activity metadata without placeholders', () => {
    const lastSeenAt = new Date('2026-04-16T00:00:00Z')
    const createdAt = new Date('2026-04-15T00:00:00Z')
    mockUseStreamingResource.mockReturnValue(
      sessionsResult({
        sessions: [
          {
            peerId: 'peer-browser',
            currentSession: false,
            kind: AccountSessionKind.AccountSessionKind_ACCOUNT_SESSION_KIND_CLOUD_AUTH_SESSION,
            label: 'Browser session',
            deviceType: 'web',
            clientName: 'Chrome',
            os: 'macOS',
            location: 'Portland, OR',
            lastSeenAt,
          },
          {
            peerId: 'peer-desktop',
            currentSession: false,
            kind: AccountSessionKind.AccountSessionKind_ACCOUNT_SESSION_KIND_CLOUD_AUTH_SESSION,
            label: 'Desktop session',
            deviceType: 'desktop',
            clientName: 'Spacewave Desktop',
            os: 'Linux',
            location: 'Berlin, DE',
            createdAt,
          },
        ],
      }),
    )
    render(<SessionsSection account={mockAccountResource} isLocal={false} />)

    expect(
      screen.getByText(
        `Last seen ${lastSeenAt.toLocaleDateString()} · web · Chrome · macOS · Portland, OR`,
      ),
    ).toBeDefined()
    expect(
      screen.getByText(
        `Signed in ${createdAt.toLocaleDateString()} · desktop · Spacewave Desktop · Linux · Berlin, DE`,
      ),
    ).toBeDefined()
    expect(screen.queryByText('Cloud session')).toBeNull()
    expect(screen.queryByText('Linked device')).toBeNull()
  })

  it('says the devices did not load and retries', () => {
    const retry = vi.fn()
    mockUseStreamingResource.mockReturnValue({
      ...sessionsResult(null),
      error: new Error('stream closed'),
      retry,
    })
    render(<SessionsSection account={mockAccountResource} isLocal />)

    expect(screen.getByRole('alert').textContent).toContain('stream closed')
    expect(screen.queryByText('No other devices yet.')).toBeNull()
    fireEvent.click(screen.getByRole('button', { name: 'Retry' }))
    expect(retry).toHaveBeenCalledOnce()
  })

  it('does not mount cloud auth confirmation for local sessions', () => {
    mockUseStreamingResource.mockReturnValue(
      sessionsResult({
        sessions: [
          {
            peerId: 'peer-1',
            label: 'Laptop',
            kind: AccountSessionKind.AccountSessionKind_ACCOUNT_SESSION_KIND_LOCAL_SESSION,
          },
        ],
      }),
    )
    render(<SessionsSection account={mockAccountResource} isLocal />)

    expect(mockAuthConfirmDialog).not.toHaveBeenCalled()
  })

  it('unlinks a linked device only after its row asks', async () => {
    mockUseStreamingResource.mockReturnValue(
      sessionsResult({
        sessions: [
          {
            peerId: 'peer-1',
            label: 'Laptop',
            kind: AccountSessionKind.AccountSessionKind_ACCOUNT_SESSION_KIND_LOCAL_SESSION,
          },
        ],
      }),
    )
    render(<SessionsSection account={mockAccountResource} isLocal />)

    // Cancel closes the question and unlinks nothing.
    fireEvent.click(screen.getByRole('button', { name: 'Unlink Laptop' }))
    fireEvent.click(screen.getByRole('button', { name: 'Cancel' }))
    expect(screen.queryByRole('button', { name: 'Unlink' })).toBeNull()

    fireEvent.click(screen.getByRole('button', { name: 'Unlink Laptop' }))
    expect(mockAccountValue.revokeSession).not.toHaveBeenCalled()
    fireEvent.click(screen.getByRole('button', { name: 'Unlink' }))
    await waitFor(() => {
      expect(mockAccountValue.revokeSession).toHaveBeenCalledWith({
        sessionPeerId: 'peer-1',
      })
    })
  })

  it.each(['unlinked', 'refused'])(
    'keeps the state of one device when another is %s',
    async (answer) => {
      const laptop = Promise.withResolvers<void>()
      const phone = Promise.withResolvers<void>()
      mockAccountValue.revokeSession
        .mockReturnValueOnce(laptop.promise)
        .mockReturnValueOnce(phone.promise)
      const kind =
        AccountSessionKind.AccountSessionKind_ACCOUNT_SESSION_KIND_LOCAL_SESSION
      mockUseStreamingResource.mockReturnValue(
        sessionsResult({
          sessions: [
            { peerId: 'peer-1', label: 'Laptop', kind },
            { peerId: 'peer-2', label: 'Phone', kind },
            { peerId: 'peer-3', label: 'Tablet', kind },
          ],
        }),
      )
      render(<SessionsSection account={mockAccountResource} isLocal />)

      // Unlink the laptop, then the phone, then ask about the tablet.
      fireEvent.click(screen.getByRole('button', { name: 'Unlink Laptop' }))
      fireEvent.click(screen.getByRole('button', { name: 'Unlink' }))
      fireEvent.click(screen.getByRole('button', { name: 'Unlink Phone' }))
      fireEvent.click(screen.getByRole('button', { name: 'Unlink' }))
      fireEvent.click(screen.getByRole('button', { name: 'Unlink Tablet' }))
      expect(
        screen.getAllByRole('button', { name: 'Unlinking…' }),
      ).toHaveLength(2)

      // The laptop's answer ends only the laptop's removal.
      await act(async () => {
        if (answer === 'unlinked') laptop.resolve()
        else laptop.reject(new Error('connection closed'))
      })
      expect(
        screen.getByRole('button', { name: 'Unlink Laptop' }),
      ).toBeDefined()
      expect(
        screen.getByRole<HTMLButtonElement>('button', { name: 'Unlinking…' })
          .disabled,
      ).toBe(true)
      expect(screen.queryByRole('button', { name: 'Unlink Tablet' })).toBeNull()
      expect(screen.getByRole('button', { name: 'Unlink' })).toBeDefined()

      await act(async () => phone.resolve())
      expect(screen.getByRole('button', { name: 'Unlink Phone' })).toBeDefined()
      expect(screen.getByRole('button', { name: 'Unlink' })).toBeDefined()
    },
  )

  it('keeps the step-up of one device when another logs out', async () => {
    const safari = Promise.withResolvers<void>()
    mockAccountValue.revokeSession.mockReturnValueOnce(safari.promise)
    const kind =
      AccountSessionKind.AccountSessionKind_ACCOUNT_SESSION_KIND_CLOUD_AUTH_SESSION
    mockUseStreamingResource.mockReturnValue(
      sessionsResult({
        sessions: [
          { peerId: 'peer-1', label: 'Safari', kind },
          { peerId: 'peer-2', label: 'Chrome', kind },
        ],
      }),
    )
    render(<SessionsSection account={mockAccountResource} isLocal={false} />)

    fireEvent.click(screen.getByRole('button', { name: 'Log out Safari' }))
    fireEvent.click(screen.getByText('Confirm Session Revoke'))
    fireEvent.click(screen.getByRole('button', { name: 'Log out Chrome' }))
    await act(async () => safari.resolve())

    fireEvent.click(screen.getByText('Confirm Session Revoke'))
    expect(mockAccountValue.revokeSession).toHaveBeenLastCalledWith(
      expect.objectContaining({ sessionPeerId: 'peer-2' }),
    )
  })

  it('revokes a cloud non-current session with confirmation', async () => {
    mockUseStreamingResource.mockReturnValue(
      sessionsResult({
        sessions: [
          {
            peerId: 'peer-2',
            label: 'Safari',
            kind: AccountSessionKind.AccountSessionKind_ACCOUNT_SESSION_KIND_CLOUD_AUTH_SESSION,
          },
        ],
      }),
    )
    render(<SessionsSection account={mockAccountResource} isLocal={false} />)

    fireEvent.click(screen.getByRole('button', { name: 'Log out Safari' }))
    fireEvent.click(screen.getByText('Confirm Session Revoke'))
    await waitFor(() => {
      expect(mockAccountValue.revokeSession).toHaveBeenCalledWith({
        sessionPeerId: 'peer-2',
        credential: {
          credential: { case: 'password', value: 'secret' },
        },
      })
    })
  })

  it('does not render a destructive action for the current session row', () => {
    mockUseStreamingResource.mockReturnValue(
      sessionsResult({
        sessions: [
          {
            peerId: 'peer-current',
            currentSession: true,
            kind: AccountSessionKind.AccountSessionKind_ACCOUNT_SESSION_KIND_CLOUD_AUTH_SESSION,
          },
        ],
      }),
    )
    render(<SessionsSection account={mockAccountResource} isLocal={false} />)

    expect(screen.queryByRole('button', { name: /^Log out/ })).toBeNull()
    expect(screen.queryByRole('button', { name: /^Unlink/ })).toBeNull()
  })
})
