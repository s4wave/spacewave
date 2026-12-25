import { describe, it, expect, vi, afterEach } from 'vitest'
import {
  render,
  screen,
  cleanup,
  fireEvent,
  act,
  waitFor,
} from '@testing-library/react'
import { PinUnlockOverlay } from './PinUnlockOverlay.js'
import {
  SessionRecoveryState,
  type SessionMetadata,
} from '@s4wave/core/session/session.pb.js'

vi.mock('@s4wave/web/router/router-context.js', () => ({
  useNavigate: () => vi.fn(),
}))

vi.mock('@s4wave/app/landing/AnimatedLogo.js', () => ({
  default: () => <div data-testid="animated-logo" />,
}))

vi.mock('@s4wave/web/contexts/resource-contexts.js', () => ({
  useSessionIndex: () => 1,
}))

describe('PinUnlockOverlay', () => {
  afterEach(() => {
    cleanup()
    vi.restoreAllMocks()
  })

  const baseMetadata: SessionMetadata = {
    displayName: 'Test Session',
    providerDisplayName: 'Test Provider',
  }

  it('renders the session display name', () => {
    render(
      <PinUnlockOverlay
        metadata={baseMetadata}
        onUnlock={vi.fn()}
        onReset={vi.fn()}
      />,
    )
    expect(screen.getByText('Test Session')).toBeDefined()
  })

  it('renders "Locked account" when displayName is empty', () => {
    render(
      <PinUnlockOverlay
        metadata={{ providerDisplayName: 'Provider' }}
        onUnlock={vi.fn()}
        onReset={vi.fn()}
      />,
    )
    expect(screen.getByText('Locked account')).toBeDefined()
  })

  it('renders provider display name', () => {
    render(
      <PinUnlockOverlay
        metadata={baseMetadata}
        onUnlock={vi.fn()}
        onReset={vi.fn()}
      />,
    )
    expect(screen.getByText('Test Provider')).toBeDefined()
  })

  it('does not render provider name when not provided', () => {
    render(
      <PinUnlockOverlay
        metadata={{ displayName: 'Session' }}
        onUnlock={vi.fn()}
        onReset={vi.fn()}
      />,
    )
    expect(screen.queryByText('Test Provider')).toBeNull()
  })

  it('renders PIN input field', () => {
    render(
      <PinUnlockOverlay
        metadata={baseMetadata}
        onUnlock={vi.fn()}
        onReset={vi.fn()}
      />,
    )
    expect(screen.getByPlaceholderText('PIN')).toBeDefined()
  })

  it('renders "Enter PIN to unlock" label', () => {
    render(
      <PinUnlockOverlay
        metadata={baseMetadata}
        onUnlock={vi.fn()}
        onReset={vi.fn()}
      />,
    )
    expect(screen.getByText('Enter PIN to unlock')).toBeDefined()
  })

  it('renders unlock button', () => {
    render(
      <PinUnlockOverlay
        metadata={baseMetadata}
        onUnlock={vi.fn()}
        onReset={vi.fn()}
      />,
    )
    expect(screen.getByText('Unlock')).toBeDefined()
  })

  it('disables unlock button when PIN is empty', () => {
    render(
      <PinUnlockOverlay
        metadata={baseMetadata}
        onUnlock={vi.fn()}
        onReset={vi.fn()}
      />,
    )
    const unlockButton = screen.getByText('Unlock').closest('button')
    expect(unlockButton?.hasAttribute('disabled')).toBe(true)
  })

  it('enables unlock button when PIN has content', () => {
    render(
      <PinUnlockOverlay
        metadata={baseMetadata}
        onUnlock={vi.fn()}
        onReset={vi.fn()}
      />,
    )
    const input = screen.getByPlaceholderText('PIN')
    fireEvent.change(input, { target: { value: '1234' } })
    const unlockButton = screen.getByText('Unlock').closest('button')
    expect(unlockButton?.hasAttribute('disabled')).toBe(false)
  })

  it('shows error when unlock rejects', async () => {
    const onUnlock = vi.fn()
    render(
      <PinUnlockOverlay
        metadata={baseMetadata}
        onUnlock={onUnlock}
        onReset={vi.fn()}
      />,
    )
    // The unlock button is disabled when the PIN is empty, but the handleUnlock
    // function also guards against an empty PIN. The test checks the error
    // display by entering a PIN, triggering unlock with a rejection, then
    // checking the error.
    const input = screen.getByPlaceholderText('PIN')
    fireEvent.change(input, { target: { value: '9999' } })

    onUnlock.mockRejectedValueOnce(new Error('wrong PIN or corrupted lock key'))

    const unlockButton = screen.getByText('Unlock').closest('button')
    act(() => {
      fireEvent.click(unlockButton!)
    })
    await waitFor(() => {
      expect(screen.getByRole('alert').textContent).toContain('Wrong PIN.')
    })
    expect(screen.queryByText(/corrupted/)).toBeNull()

    // Typing again clears the old error.
    fireEvent.change(input, { target: { value: '1' } })
    expect(screen.queryByRole('alert')).toBeNull()
  })

  it('shows "Unlocking..." text during unlock', () => {
    // Use a promise that never resolves to keep the unlocking state active.
    const onUnlock = vi.fn(() => new Promise<void>(() => {}))
    render(
      <PinUnlockOverlay
        metadata={baseMetadata}
        onUnlock={onUnlock}
        onReset={vi.fn()}
      />,
    )
    const input = screen.getByPlaceholderText('PIN')
    fireEvent.change(input, { target: { value: '1234' } })

    const unlockButton = screen.getByText('Unlock').closest('button')
    act(() => {
      fireEvent.click(unlockButton!)
    })
    expect(screen.getByText('Unlocking…')).toBeDefined()
  })

  it('renders "Forgot PIN?" button', () => {
    render(
      <PinUnlockOverlay
        metadata={baseMetadata}
        onUnlock={vi.fn()}
        onReset={vi.fn()}
      />,
    )
    expect(screen.getByText('Forgot PIN?')).toBeDefined()
  })

  it('shows forgot PIN help text when "Forgot PIN?" is clicked', () => {
    render(
      <PinUnlockOverlay
        metadata={baseMetadata}
        onUnlock={vi.fn()}
        onReset={vi.fn()}
      />,
    )
    fireEvent.click(screen.getByText('Forgot PIN?'))
    expect(
      screen.getByText(
        /Re-authenticate with your account password or backup key/,
      ),
    ).toBeDefined()
  })

  it('shows local no-recovery guidance instead of the credential form', () => {
    render(
      <PinUnlockOverlay
        metadata={{
          ...baseMetadata,
          providerId: 'local',
          recoveryState: SessionRecoveryState.UNAVAILABLE,
        }}
        onUnlock={vi.fn()}
        onReset={vi.fn()}
      />,
    )

    fireEvent.click(screen.getByText('Forgot PIN?'))

    expect(
      screen.getByText(/no recovery password or backup key/i),
    ).toBeDefined()
    expect(screen.getByText(/PIN is the only unlock method/i)).toBeDefined()
    expect(
      screen.queryByText(
        /Re-authenticate with your account password or backup key/,
      ),
    ).toBeNull()
    expect(screen.queryByPlaceholderText('Enter your password')).toBeNull()
    expect(screen.getByText('Back to PIN entry')).toBeDefined()
    expect(screen.getByText('Accounts')).toBeDefined()
  })

  it('hides forgot PIN help text when "Back to PIN entry" is clicked', () => {
    render(
      <PinUnlockOverlay
        metadata={baseMetadata}
        onUnlock={vi.fn()}
        onReset={vi.fn()}
      />,
    )
    fireEvent.click(screen.getByText('Forgot PIN?'))
    expect(
      screen.getByText(
        /Re-authenticate with your account password or backup key/,
      ),
    ).toBeDefined()
    fireEvent.click(screen.getByText('Back to PIN entry'))
    expect(
      screen.queryByText(
        /Re-authenticate with your account password or backup key/,
      ),
    ).toBeNull()
  })

  it('renders "Accounts" back button', () => {
    render(
      <PinUnlockOverlay
        metadata={baseMetadata}
        onUnlock={vi.fn()}
        onReset={vi.fn()}
      />,
    )
    expect(screen.getByText('Accounts')).toBeDefined()
  })

  it('renders password type input for PIN', () => {
    render(
      <PinUnlockOverlay
        metadata={baseMetadata}
        onUnlock={vi.fn()}
        onReset={vi.fn()}
      />,
    )
    const input = screen.getByPlaceholderText('PIN')
    expect(input.getAttribute('type')).toBe('password')
  })
})
