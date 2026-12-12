import {
  act,
  cleanup,
  fireEvent,
  render,
  screen,
  waitFor,
} from '@testing-library/react'
import userEvent from '@testing-library/user-event'
import { afterEach, beforeEach, describe, expect, it, vi } from 'vitest'

import {
  LoginForm,
  type LoginResult,
  type SignInProgressReporter,
} from './login-form.js'
import { slowKeyDerivationNote } from './credential/password-sign-in-notes.js'

const mockIsDesktop = vi.hoisted(() => ({ value: false }))

vi.mock('@aptre/bldr', () => ({
  get isDesktop() {
    return mockIsDesktop.value
  },
}))

vi.mock('@s4wave/web/ui/tooltip.js', () => ({
  Tooltip: ({ children }: { children: React.ReactNode }) => <>{children}</>,
  TooltipTrigger: ({ children }: { children: React.ReactNode }) => (
    <>{children}</>
  ),
  TooltipContent: ({ children }: { children: React.ReactNode }) => (
    <>{children}</>
  ),
}))

vi.mock('@s4wave/web/ui/turnstile.js', () => ({
  Turnstile: () => null,
}))

vi.mock('@s4wave/web/ui/dialog.js', () => ({
  Dialog: ({ children, open }: { children: React.ReactNode; open: boolean }) =>
    open ? <>{children}</> : null,
  DialogContent: ({ children }: { children: React.ReactNode }) => (
    <>{children}</>
  ),
  DialogDescription: ({ children }: { children: React.ReactNode }) => (
    <>{children}</>
  ),
  DialogFooter: ({ children }: { children: React.ReactNode }) => (
    <>{children}</>
  ),
  DialogHeader: ({ children }: { children: React.ReactNode }) => (
    <>{children}</>
  ),
  DialogTitle: ({ children }: { children: React.ReactNode }) => <>{children}</>,
}))

describe('LoginForm SSO provider visibility', () => {
  beforeEach(() => {
    mockIsDesktop.value = false
  })

  afterEach(() => {
    cleanup()
    vi.useRealTimers()
  })

  it('shows only configured SSO providers', () => {
    render(
      <LoginForm
        cloudProviderConfig={{
          googleSsoEnabled: true,
          githubSsoEnabled: false,
          turnstileSiteKey: '',
        }}
        onSignInWithSSO={vi.fn()}
      />,
    )

    expect(screen.getByText('Google')).toBeDefined()
    expect(screen.queryByText('GitHub')).toBeNull()
  })

  it('calls onSignInWithSSO directly on desktop without showing browser modal', () => {
    mockIsDesktop.value = true
    const onSignInWithSSO = vi.fn()

    render(
      <LoginForm
        cloudProviderConfig={{
          googleSsoEnabled: true,
          githubSsoEnabled: false,
          turnstileSiteKey: '',
        }}
        onSignInWithSSO={onSignInWithSSO}
      />,
    )

    screen.getByText('Google').click()
    expect(onSignInWithSSO).toHaveBeenCalledWith('google')
    expect(screen.queryByText(/Continue sign-in in your browser/)).toBeNull()
  })

  it('reports auth busy while SSO sign-in is pending', async () => {
    mockIsDesktop.value = true
    const onAuthBusyChange = vi.fn()
    let resolveSSO: () => void = () => {}
    const onSignInWithSSO = vi.fn(
      () =>
        new Promise<void>((resolve) => {
          resolveSSO = resolve
        }),
    )

    render(
      <LoginForm
        cloudProviderConfig={{
          googleSsoEnabled: true,
          githubSsoEnabled: false,
          turnstileSiteKey: '',
        }}
        onSignInWithSSO={onSignInWithSSO}
        onAuthBusyChange={onAuthBusyChange}
      />,
    )

    screen.getByText('Google').click()

    await waitFor(() => {
      expect(onAuthBusyChange).toHaveBeenLastCalledWith(true)
    })

    resolveSSO()

    await waitFor(() => {
      expect(onAuthBusyChange).toHaveBeenLastCalledWith(false)
    })
  })

  it('prefills the username field when provided', () => {
    render(
      <LoginForm
        initialUsername="casey"
        cloudProviderConfig={{ turnstileSiteKey: '' }}
      />,
    )

    expect(screen.getByDisplayValue('casey')).toBeDefined()
  })
})

describe('LoginForm clickwrap consent', () => {
  beforeEach(() => {
    mockIsDesktop.value = true
  })

  afterEach(() => {
    cleanup()
    vi.useRealTimers()
  })

  it('does not show or require clickwrap consent during sign-in', async () => {
    const user = userEvent.setup()
    const onLoginWithPassword = vi.fn().mockResolvedValue({
      type: 'error',
      errorCode: 'wrong_password',
    })

    render(
      <LoginForm
        cloudProviderConfig={{ turnstileSiteKey: '' }}
        onLoginWithPassword={onLoginWithPassword}
      />,
    )

    expect(screen.queryByRole('checkbox')).toBeNull()

    fireEvent.change(screen.getByPlaceholderText('alice'), {
      target: { value: 'alice' },
    })
    fireEvent.change(screen.getByPlaceholderText('Enter password'), {
      target: { value: 'password123' },
    })
    await user.click(
      screen.getByRole('button', { name: 'Continue with password' }),
    )

    await waitFor(() => {
      expect(onLoginWithPassword).toHaveBeenCalledWith(
        'alice',
        'password123',
        '',
        expect.any(Function),
      )
    })
  })

  it('shows progress details while password sign-in is pending', async () => {
    const user = userEvent.setup()
    let resolveLogin: (result: {
      type: 'session'
      sessionIndex: number
    }) => void = () => {}
    const onLoginWithPassword = vi.fn(
      () =>
        new Promise<LoginResult>((resolve) => {
          resolveLogin = resolve
        }),
    )

    render(
      <LoginForm
        cloudProviderConfig={{ turnstileSiteKey: '' }}
        onLoginWithPassword={onLoginWithPassword}
      />,
    )

    fireEvent.change(screen.getByPlaceholderText('alice'), {
      target: { value: 'alice' },
    })
    fireEvent.change(screen.getByPlaceholderText('Enter password'), {
      target: { value: 'password123' },
    })
    await user.click(
      screen.getByRole('button', { name: 'Continue with password' }),
    )

    expect(await screen.findByText('Signing in securely')).toBeDefined()
    expect(screen.getByText('Deriving your key on this device')).toBeDefined()
    expect(screen.queryByText('or sign in with')).toBeNull()
    expect(screen.queryByText('Backup key (.pem)')).toBeNull()

    resolveLogin({ type: 'session', sessionIndex: 1 })
  })

  it('shows and requires clickwrap consent during account creation', async () => {
    const user = userEvent.setup()
    const onLoginWithPassword = vi.fn().mockResolvedValue({
      type: 'new_account',
    })
    const onCreateAccountWithPassword = vi.fn().mockResolvedValue({
      sessionIndex: 1,
    })

    render(
      <LoginForm
        cloudProviderConfig={{ turnstileSiteKey: '' }}
        onLoginWithPassword={onLoginWithPassword}
        onCreateAccountWithPassword={onCreateAccountWithPassword}
      />,
    )

    fireEvent.change(screen.getByPlaceholderText('alice'), {
      target: { value: 'alice' },
    })
    fireEvent.change(screen.getByPlaceholderText('Enter password'), {
      target: { value: 'password123' },
    })
    await user.click(
      screen.getByRole('button', { name: 'Continue with password' }),
    )

    await screen.findByPlaceholderText('Confirm password')
    expect(
      screen.getByRole('button', { name: 'Confirm and create account' }),
    ).toHaveProperty('disabled', true)

    fireEvent.change(screen.getByPlaceholderText('Confirm password'), {
      target: { value: 'password123' },
    })
    expect(
      screen.getByRole('button', { name: 'Confirm and create account' }),
    ).toHaveProperty('disabled', true)

    await user.click(screen.getByRole('checkbox'))

    await waitFor(() => {
      expect(
        screen.getByRole('button', { name: 'Confirm and create account' }),
      ).toHaveProperty('disabled', false)
    })

    await user.click(
      screen.getByRole('button', { name: 'Confirm and create account' }),
    )

    await waitFor(() => {
      expect(onCreateAccountWithPassword).toHaveBeenCalledWith(
        'alice',
        'password123',
        '',
        expect.any(Function),
      )
    })
  })
})

// pendingPasswordLogin returns an onLoginWithPassword handler whose request
// stays open until the test settles it, with the progress reporter the form
// passed to its latest call.
function pendingPasswordLogin() {
  const calls: {
    report: SignInProgressReporter
    resolve: (result: LoginResult) => void
    reject: (err: Error) => void
  }[] = []
  const onLoginWithPassword = vi.fn(
    (
      _username: string,
      _password: string,
      _token: string,
      report: SignInProgressReporter,
    ) =>
      new Promise<LoginResult>((resolve, reject) => {
        calls.push({ report, resolve, reject })
      }),
  )
  const latest = () => {
    const call = calls.at(-1)
    if (!call) throw new Error('onLoginWithPassword was not called')
    return call
  }
  return { onLoginWithPassword, calls, latest }
}

// submitPassword fills the form and submits it, flushing the submit's
// microtasks inside act.
async function submitPassword(password = 'password123') {
  fireEvent.change(screen.getByPlaceholderText('alice'), {
    target: { value: 'alice' },
  })
  fireEvent.change(screen.getByPlaceholderText('Enter password'), {
    target: { value: password },
  })
  await act(async () => {
    fireEvent.click(
      screen.getByRole('button', { name: 'Continue with password' }),
    )
  })
}

// settle runs fn inside act and flushes the promises it settles.
async function settle(fn: () => void) {
  await act(async () => {
    fn()
    await Promise.resolve()
  })
}

// stepState returns the rendered state of the progress step with label.
function stepState(label: string): string | null | undefined {
  return screen.getByText(label).closest('li')?.getAttribute('data-step-state')
}

describe('LoginForm password sign-in progress', () => {
  beforeEach(() => {
    mockIsDesktop.value = true
    vi.useFakeTimers()
  })

  afterEach(() => {
    cleanup()
    vi.useRealTimers()
  })

  it('tracks the phases the caller reports through to the session', async () => {
    // Submit and see key derivation running.
    const login = pendingPasswordLogin()
    const onNavigateToSession = vi.fn()
    render(
      <LoginForm
        cloudProviderConfig={{ turnstileSiteKey: '' }}
        onLoginWithPassword={login.onLoginWithPassword}
        onNavigateToSession={onNavigateToSession}
      />,
    )
    await submitPassword()
    expect(stepState('Deriving your key on this device')).toBe('active')
    expect(screen.getByRole('status').textContent).toContain('Step 1 of 3')

    // The caller reports registration, then the legacy key retry.
    await settle(() => login.latest().report('registering_session'))
    expect(stepState('Deriving your key on this device')).toBe('done')
    expect(stepState('Registering this session with Spacewave')).toBe('active')
    await settle(() => login.latest().report('legacy_retry'))
    expect(stepState('Retrying with your previous account key')).toBe('active')

    // The caller reports completing while it opens the session.
    await settle(() => login.latest().report('completing'))
    expect(stepState('Opening your session')).toBe('active')
    expect(screen.getByRole('status').textContent).toContain('Step 3 of 3')

    // The session result navigates and closes the card.
    await settle(() =>
      login.latest().resolve({ type: 'session', sessionIndex: 3 }),
    )
    expect(onNavigateToSession).toHaveBeenCalledWith(3, false)
    expect(screen.queryByText('Signing in securely')).toBeNull()
  })

  it('shows a live timer and the slow derivation note during key derivation', async () => {
    // Submit and read the timer at zero.
    const login = pendingPasswordLogin()
    render(
      <LoginForm
        cloudProviderConfig={{ turnstileSiteKey: '' }}
        onLoginWithPassword={login.onLoginWithPassword}
      />,
    )
    await submitPassword()
    expect(screen.getByRole('timer').textContent).toBe('0s')
    expect(screen.queryByText(slowKeyDerivationNote)).toBeNull()

    // The timer counts while the key derives and the note appears at 5s.
    act(() => {
      vi.advanceTimersByTime(5000)
    })
    expect(screen.getByRole('timer').textContent).toBe('5s')
    expect(screen.getByText(slowKeyDerivationNote)).toBeDefined()

    // A four minute derivation, as seen in production, keeps counting.
    act(() => {
      vi.advanceTimersByTime(235_000)
    })
    expect(screen.getByRole('timer').textContent).toBe('4m 00s')

    // Registration ends the note and restarts the step timer.
    await settle(() => login.latest().report('registering_session'))
    expect(screen.queryByText(slowKeyDerivationNote)).toBeNull()
    expect(screen.getByRole('timer').textContent).toBe('0s')
  })

  it('returns to the form with the error when the password is wrong', async () => {
    // Fail the request with a wrong password result.
    const login = pendingPasswordLogin()
    render(
      <LoginForm
        cloudProviderConfig={{ turnstileSiteKey: '' }}
        onLoginWithPassword={login.onLoginWithPassword}
      />,
    )
    await submitPassword()
    await settle(() => login.latest().report('registering_session'))
    await settle(() =>
      login.latest().resolve({ type: 'error', errorCode: 'wrong_password' }),
    )

    // The card closes and the form takes input again with the error.
    expect(screen.queryByText('Signing in securely')).toBeNull()
    expect(screen.queryByRole('timer')).toBeNull()
    expect(screen.getByText('Wrong password.')).toBeDefined()
    expect(
      screen.getByPlaceholderText('Enter password').hasAttribute('disabled'),
    ).toBe(false)
    expect(
      screen.getByRole('button', { name: 'Continue with password' }),
    ).toHaveProperty('disabled', false)
    expect(screen.getByText('or sign in with')).toBeDefined()

    // A late report from the failed attempt does not reopen the card.
    await settle(() => login.latest().report('completing'))
    expect(screen.queryByText('Signing in securely')).toBeNull()
  })

  it('returns to the form when the request throws and retries cleanly', async () => {
    // Fail the first request with an error.
    const login = pendingPasswordLogin()
    render(
      <LoginForm
        cloudProviderConfig={{ turnstileSiteKey: '' }}
        onLoginWithPassword={login.onLoginWithPassword}
      />,
    )
    await submitPassword()
    act(() => {
      vi.advanceTimersByTime(7000)
    })
    await settle(() =>
      login.latest().reject(new Error('session register failed')),
    )
    expect(screen.getByText('session register failed')).toBeDefined()
    expect(screen.queryByRole('timer')).toBeNull()

    // Editing the password clears the error.
    await submitPassword('password1234')
    expect(screen.queryByText('session register failed')).toBeNull()

    // The retry is a new attempt that starts deriving at zero.
    expect(login.onLoginWithPassword).toHaveBeenCalledTimes(2)
    expect(stepState('Deriving your key on this device')).toBe('active')
    expect(screen.getByRole('timer').textContent).toBe('0s')
    expect(screen.queryByText(slowKeyDerivationNote)).toBeNull()

    // A report through the first attempt's reporter is ignored.
    const [first] = login.calls
    await settle(() => first?.report('completing'))
    expect(stepState('Deriving your key on this device')).toBe('active')
  })

  it('opens the account creation form when no account exists', async () => {
    // Answer the login with new_account.
    const login = pendingPasswordLogin()
    render(
      <LoginForm
        cloudProviderConfig={{ turnstileSiteKey: '' }}
        onLoginWithPassword={login.onLoginWithPassword}
      />,
    )
    await submitPassword()
    await settle(() => login.latest().resolve({ type: 'new_account' }))

    // The card closes and the confirmation field appears.
    expect(screen.queryByText('Signing in securely')).toBeNull()
    expect(screen.getByPlaceholderText('Confirm password')).toBeDefined()
  })

  it('tracks the account creation flow through to its first session', async () => {
    // Reach account creation and confirm it.
    const login = pendingPasswordLogin()
    let reportCreate: SignInProgressReporter = () => {}
    let resolveCreate: (result: { sessionIndex: number }) => void = () => {}
    const onCreateAccountWithPassword = vi.fn(
      (
        _username: string,
        _password: string,
        _token: string,
        report: SignInProgressReporter,
      ) =>
        new Promise<{ sessionIndex: number }>((resolve) => {
          reportCreate = report
          resolveCreate = resolve
        }),
    )
    const onNavigateToSession = vi.fn()
    render(
      <LoginForm
        cloudProviderConfig={{ turnstileSiteKey: '' }}
        onLoginWithPassword={login.onLoginWithPassword}
        onCreateAccountWithPassword={onCreateAccountWithPassword}
        onNavigateToSession={onNavigateToSession}
      />,
    )
    await submitPassword()
    await settle(() => login.latest().resolve({ type: 'new_account' }))
    fireEvent.change(screen.getByPlaceholderText('Confirm password'), {
      target: { value: 'password123' },
    })
    fireEvent.click(screen.getByRole('checkbox'))
    await act(async () => {
      fireEvent.click(
        screen.getByRole('button', { name: 'Confirm and create account' }),
      )
    })

    // Creation derives the key, then creates the account.
    expect(screen.getByText('Creating your secure account')).toBeDefined()
    expect(stepState('Deriving your key on this device')).toBe('active')
    await settle(() => reportCreate('registering_session'))
    expect(stepState('Creating your account')).toBe('active')

    // The created session navigates as new.
    await settle(() => resolveCreate({ sessionIndex: 2 }))
    expect(onNavigateToSession).toHaveBeenCalledWith(2, true)
  })

  it('stops its timer and ignores late results after unmount', async () => {
    // Submit and confirm the progress card holds a timer.
    const login = pendingPasswordLogin()
    const onNavigateToSession = vi.fn()
    const { unmount } = render(
      <LoginForm
        cloudProviderConfig={{ turnstileSiteKey: '' }}
        onLoginWithPassword={login.onLoginWithPassword}
        onNavigateToSession={onNavigateToSession}
      />,
    )
    await submitPassword()
    expect(vi.getTimerCount()).toBeGreaterThan(0)

    // Unmounting mid-derivation clears every timer.
    unmount()
    expect(vi.getTimerCount()).toBe(0)

    // Late reports and the late result settle without schedule or error.
    await settle(() => login.latest().report('registering_session'))
    await settle(() => login.latest().reject(new Error('late failure')))
    expect(vi.getTimerCount()).toBe(0)
  })
})
