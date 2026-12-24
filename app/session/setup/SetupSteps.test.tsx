import {
  cleanup,
  fireEvent,
  render,
  screen,
  waitFor,
} from '@testing-library/react'
import { afterEach, beforeEach, describe, expect, it, vi } from 'vitest'

import { SessionLockMode } from '@s4wave/core/session/session.pb.js'

import type { LocalSessionOnboardingContextValue } from './LocalSessionOnboardingContext.js'
import { SetupSteps } from './SetupSteps.js'
import { useSetupWizard } from './useSetupWizard.js'

const setLockMode = vi.fn<(mode: number, pin?: Uint8Array) => Promise<void>>()
const markLockComplete = vi.fn()
let session: { setLockMode: typeof setLockMode } | null

vi.mock('@s4wave/web/contexts/resource-contexts.js', () => ({
  SessionContext: { useContext: () => ({ value: session }) },
}))
vi.mock('@s4wave/web/hooks/useSessionInfo.js', () => ({
  useSessionInfo: () => ({ providerId: 'local', accountId: 'account' }),
}))
vi.mock('@s4wave/web/hooks/useMountAccount.js', () => ({
  useMountAccount: () => ({ value: {} }),
}))
vi.mock('@s4wave/app/landing/AnimatedLogo.js', () => ({ default: () => null }))

function Steps() {
  const wiz = useSetupWizard({
    onboarding: { backupComplete: false, lockComplete: false },
    markLockComplete,
  } as unknown as LocalSessionOnboardingContextValue)
  return (
    <SetupSteps
      wiz={wiz}
      title="Setup"
      detail="Two steps"
      provesIdentity={false}
      onContinue={() => {}}
    >
      {null}
    </SetupSteps>
  )
}

function submitPin(pin: string, confirm: string) {
  fireEvent.click(screen.getByRole('button', { name: /Set a PIN lock/ }))
  fireEvent.click(screen.getByText('Enter PIN on each app launch.'))
  fireEvent.change(screen.getByLabelText('PIN'), { target: { value: pin } })
  fireEvent.change(screen.getByLabelText('Confirm PIN'), {
    target: { value: confirm },
  })
  fireEvent.click(screen.getByRole('button', { name: 'Set lock mode' }))
}

describe('SetupSteps', () => {
  beforeEach(() => {
    session = { setLockMode }
    setLockMode.mockReset().mockResolvedValue()
    markLockComplete.mockReset()
  })
  afterEach(cleanup)

  it('keeps the PIN card open with the reason when a PIN is refused', async () => {
    render(<Steps />)
    submitPin('2468', '2469')

    expect(await screen.findByText('PINs do not match')).toBeDefined()
    expect(screen.getByLabelText('Confirm PIN')).toBeDefined()
    expect(setLockMode).not.toHaveBeenCalled()
    expect(markLockComplete).not.toHaveBeenCalled()
  })

  it('keeps the PIN card open when the Session refuses the save', async () => {
    setLockMode.mockRejectedValue(new Error('disk is full'))
    render(<Steps />)
    submitPin('2468', '2468')

    expect(await screen.findByText('disk is full')).toBeDefined()
    expect(markLockComplete).not.toHaveBeenCalled()
  })

  it('does not finish the step before the Session is ready', async () => {
    session = null
    render(<Steps />)
    submitPin('2468', '2468')

    expect(await screen.findByText('Session not ready')).toBeDefined()
    expect(markLockComplete).not.toHaveBeenCalled()
  })

  it('saves the PIN and closes the card', async () => {
    render(<Steps />)
    submitPin('2468', '2468')

    await waitFor(() => expect(markLockComplete).toHaveBeenCalledOnce())
    expect(setLockMode).toHaveBeenCalledWith(
      SessionLockMode.PIN_ENCRYPTED,
      new TextEncoder().encode('2468'),
    )
    expect(screen.queryByLabelText('PIN')).toBeNull()
  })
})
