import { act, render, screen } from '@testing-library/react'
import { afterEach, beforeEach, describe, expect, it, vi } from 'vitest'

import { PasswordSignInProgress } from './PasswordSignInProgress.js'
import { slowKeyDerivationNote } from './password-sign-in-notes.js'
import type { ActiveSignInProgress } from './sign-in-progress.js'
import { formatElapsed } from './useElapsedSeconds.js'

// progressAt returns a running login attempt in phase, started at now.
function progressAt(
  state: ActiveSignInProgress['state'],
  flow: ActiveSignInProgress['flow'] = 'login',
): ActiveSignInProgress {
  const now = Date.now()
  return { state, attempt: 1, flow, startedAt: now, phaseStartedAt: now }
}

// stepState returns the rendered state of the step with label.
function stepState(label: string): string | null | undefined {
  return screen.getByText(label).closest('li')?.getAttribute('data-step-state')
}

// advanceSeconds moves the fake clock and runs its timers inside act.
function advanceSeconds(seconds: number) {
  act(() => {
    vi.advanceTimersByTime(seconds * 1000)
  })
}

describe('PasswordSignInProgress', () => {
  beforeEach(() => {
    vi.useFakeTimers()
  })

  afterEach(() => {
    vi.useRealTimers()
  })

  it('marks the running, done, and pending steps for each phase', () => {
    // Key derivation runs first; the later steps wait.
    const { rerender } = render(
      <PasswordSignInProgress progress={progressAt('deriving_key')} />,
    )
    expect(stepState('Deriving your key on this device')).toBe('active')
    expect(stepState('Registering this session with Spacewave')).toBe('pending')
    expect(stepState('Opening your session')).toBe('pending')
    expect(
      screen
        .getByText('Deriving your key on this device')
        .closest('li')
        ?.getAttribute('aria-current'),
    ).toBe('step')

    // Registration marks derivation done.
    rerender(
      <PasswordSignInProgress progress={progressAt('registering_session')} />,
    )
    expect(stepState('Deriving your key on this device')).toBe('done')
    expect(stepState('Registering this session with Spacewave')).toBe('active')

    // The legacy retry renames the registration step.
    rerender(<PasswordSignInProgress progress={progressAt('legacy_retry')} />)
    expect(stepState('Retrying with your previous account key')).toBe('active')

    // Completing marks both earlier steps done.
    rerender(<PasswordSignInProgress progress={progressAt('completing')} />)
    expect(stepState('Deriving your key on this device')).toBe('done')
    expect(
      screen.queryByText('Retrying with your previous account key'),
    ).toBeNull()
    expect(stepState('Registering this session with Spacewave')).toBe('done')
    expect(stepState('Opening your session')).toBe('active')
  })

  it('announces the running step in a polite live region', () => {
    // Render registration and read the status region.
    render(
      <PasswordSignInProgress progress={progressAt('registering_session')} />,
    )
    const status = screen.getByRole('status')

    // The region names the step and keeps the ticking timer out of it.
    expect(status.getAttribute('aria-live')).toBe('polite')
    expect(status.textContent).toContain(
      'Step 2 of 3: Registering this session with Spacewave',
    )
    expect(status.contains(screen.getByRole('timer'))).toBe(false)
  })

  it('shows the account creation steps for the create flow', () => {
    render(
      <PasswordSignInProgress
        progress={progressAt('deriving_key', 'create')}
      />,
    )
    expect(screen.getByText('Creating your secure account')).toBeDefined()
    expect(screen.getByText('Creating your account')).toBeDefined()
    expect(screen.getByText('Opening your first session')).toBeDefined()
  })

  it('counts the elapsed seconds of the running phase', () => {
    // The timer starts at zero.
    render(<PasswordSignInProgress progress={progressAt('deriving_key')} />)
    expect(screen.getByRole('timer').textContent).toBe('0s')

    // Each second advances the counter.
    advanceSeconds(1)
    expect(screen.getByRole('timer').textContent).toBe('1s')
    advanceSeconds(3)
    expect(screen.getByRole('timer').textContent).toBe('4s')

    // Minutes render with padded seconds.
    advanceSeconds(61)
    expect(screen.getByRole('timer').textContent).toBe('1m 05s')
  })

  it('restarts the timer when the phase changes', () => {
    // Derive for ten seconds.
    const { rerender } = render(
      <PasswordSignInProgress progress={progressAt('deriving_key')} />,
    )
    advanceSeconds(10)
    expect(screen.getByRole('timer').textContent).toBe('10s')

    // Registration starts its own count at zero.
    rerender(
      <PasswordSignInProgress progress={progressAt('registering_session')} />,
    )
    expect(screen.getByRole('timer').textContent).toBe('0s')
    advanceSeconds(2)
    expect(screen.getByRole('timer').textContent).toBe('2s')
  })

  it('explains a key derivation that runs five seconds or more', () => {
    // No note during the first seconds.
    render(<PasswordSignInProgress progress={progressAt('deriving_key')} />)
    advanceSeconds(4)
    expect(screen.queryByText(slowKeyDerivationNote)).toBeNull()

    // The note appears inside the live region at five seconds.
    advanceSeconds(1)
    const note = screen.getByText(slowKeyDerivationNote)
    expect(screen.getByRole('status').contains(note)).toBe(true)
  })

  it('shows no slow derivation note after derivation ends', () => {
    // Derive long enough to show the note.
    const { rerender } = render(
      <PasswordSignInProgress progress={progressAt('deriving_key')} />,
    )
    advanceSeconds(6)
    expect(screen.queryByText(slowKeyDerivationNote)).not.toBeNull()

    // A slow registration does not claim the key is still deriving.
    rerender(
      <PasswordSignInProgress progress={progressAt('registering_session')} />,
    )
    advanceSeconds(10)
    expect(screen.queryByText(slowKeyDerivationNote)).toBeNull()
  })

  it('clears its interval when it unmounts', () => {
    // A mounted card holds one interval.
    const { unmount } = render(
      <PasswordSignInProgress progress={progressAt('deriving_key')} />,
    )
    expect(vi.getTimerCount()).toBe(1)

    // Unmounting removes it.
    unmount()
    expect(vi.getTimerCount()).toBe(0)
  })

  it('keeps one interval across phase changes', () => {
    const { rerender } = render(
      <PasswordSignInProgress progress={progressAt('deriving_key')} />,
    )
    rerender(<PasswordSignInProgress progress={progressAt('completing')} />)
    expect(vi.getTimerCount()).toBe(1)
  })
})

describe('formatElapsed', () => {
  it('renders seconds under a minute and minutes with padded seconds', () => {
    expect(formatElapsed(0)).toBe('0s')
    expect(formatElapsed(59)).toBe('59s')
    expect(formatElapsed(60)).toBe('1m 00s')
    expect(formatElapsed(268)).toBe('4m 28s')
  })
})
