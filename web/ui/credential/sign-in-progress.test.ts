import { describe, expect, it } from 'vitest'

import {
  idleSignInProgress,
  isSignInActive,
  reduceSignInProgress,
  signInStepIndex,
  signInStepLabels,
  type SignInProgress,
  type SignInProgressEvent,
} from './sign-in-progress.js'

// startLogin is the event that begins login attempt 1 at t=1000.
const startLogin: SignInProgressEvent = {
  kind: 'start',
  attempt: 1,
  flow: 'login',
  at: 1000,
}

// runEvents folds events over the idle state.
function runEvents(...events: SignInProgressEvent[]): SignInProgress {
  return events.reduce(reduceSignInProgress, idleSignInProgress)
}

describe('reduceSignInProgress', () => {
  it('starts an attempt in deriving_key from idle', () => {
    expect(runEvents(startLogin)).toEqual({
      state: 'deriving_key',
      attempt: 1,
      flow: 'login',
      startedAt: 1000,
      phaseStartedAt: 1000,
    })
  })

  it('walks deriving_key, registering_session, legacy_retry, completing', () => {
    // Report each later phase of attempt 1 in order.
    const registering = runEvents(startLogin, {
      kind: 'report',
      attempt: 1,
      phase: 'registering_session',
      at: 2000,
    })
    const legacy = reduceSignInProgress(registering, {
      kind: 'report',
      attempt: 1,
      phase: 'legacy_retry',
      at: 3000,
    })
    const completing = reduceSignInProgress(legacy, {
      kind: 'report',
      attempt: 1,
      phase: 'completing',
      at: 4000,
    })

    // Each phase restarts the phase clock and keeps the attempt start.
    expect(registering).toMatchObject({
      state: 'registering_session',
      startedAt: 1000,
      phaseStartedAt: 2000,
    })
    expect(legacy).toMatchObject({
      state: 'legacy_retry',
      phaseStartedAt: 3000,
    })
    expect(completing).toMatchObject({
      state: 'completing',
      startedAt: 1000,
      phaseStartedAt: 4000,
    })
  })

  it('jumps from deriving_key straight to completing', () => {
    expect(
      runEvents(startLogin, {
        kind: 'report',
        attempt: 1,
        phase: 'completing',
        at: 5000,
      }).state,
    ).toBe('completing')
  })

  it('never moves an attempt back to an earlier phase', () => {
    // Reach completing, then report earlier phases.
    const completing = runEvents(startLogin, {
      kind: 'report',
      attempt: 1,
      phase: 'completing',
      at: 2000,
    })

    // The repeated and earlier reports return the same state.
    for (const phase of [
      'registering_session',
      'legacy_retry',
      'completing',
    ] as const) {
      expect(
        reduceSignInProgress(completing, {
          kind: 'report',
          attempt: 1,
          phase,
          at: 3000,
        }),
      ).toBe(completing)
    }
  })

  it('ignores reports, failures, and finishes of another attempt', () => {
    // Run attempt 2 and send events tagged with attempt 1.
    const running = runEvents({ ...startLogin, attempt: 2 })
    const stale: SignInProgressEvent[] = [
      { kind: 'report', attempt: 1, phase: 'completing', at: 2000 },
      { kind: 'fail', attempt: 1 },
      { kind: 'finish', attempt: 1 },
    ]

    // None of them changes attempt 2.
    for (const event of stale) {
      expect(reduceSignInProgress(running, event)).toBe(running)
    }
  })

  it('ignores reports, failures, and finishes while idle', () => {
    for (const event of [
      { kind: 'report', attempt: 1, phase: 'completing', at: 1 },
      { kind: 'fail', attempt: 1 },
      { kind: 'finish', attempt: 1 },
      { kind: 'dismiss' },
    ] satisfies SignInProgressEvent[]) {
      expect(reduceSignInProgress(idleSignInProgress, event)).toBe(
        idleSignInProgress,
      )
    }
  })

  it('records the failed phase and stays failed past a late finish', () => {
    // Fail attempt 1 while it registers the session.
    const failed = runEvents(
      startLogin,
      { kind: 'report', attempt: 1, phase: 'registering_session', at: 2000 },
      { kind: 'fail', attempt: 1 },
    )
    expect(failed).toEqual({
      state: 'error',
      attempt: 1,
      flow: 'login',
      failedPhase: 'registering_session',
    })

    // The finally block's finish and a late report leave the failure.
    expect(reduceSignInProgress(failed, { kind: 'finish', attempt: 1 })).toBe(
      failed,
    )
    expect(
      reduceSignInProgress(failed, {
        kind: 'report',
        attempt: 1,
        phase: 'completing',
        at: 3000,
      }),
    ).toBe(failed)
  })

  it('returns to idle when the running attempt finishes', () => {
    expect(runEvents(startLogin, { kind: 'finish', attempt: 1 })).toBe(
      idleSignInProgress,
    )
  })

  it('clears a failure on dismiss and keeps a running attempt', () => {
    // Dismiss returns a failed attempt to idle.
    const failed = runEvents(startLogin, { kind: 'fail', attempt: 1 })
    expect(reduceSignInProgress(failed, { kind: 'dismiss' })).toBe(
      idleSignInProgress,
    )

    // Dismiss does not stop a running attempt.
    const running = runEvents(startLogin)
    expect(reduceSignInProgress(running, { kind: 'dismiss' })).toBe(running)
  })

  it('retries from a failure as a new attempt', () => {
    const retried = runEvents(
      startLogin,
      { kind: 'fail', attempt: 1 },
      { kind: 'start', attempt: 2, flow: 'login', at: 9000 },
    )
    expect(retried).toMatchObject({
      state: 'deriving_key',
      attempt: 2,
      phaseStartedAt: 9000,
    })
  })

  it('ignores a second start while an attempt runs', () => {
    const running = runEvents(startLogin)
    expect(
      reduceSignInProgress(running, { ...startLogin, attempt: 2, at: 5000 }),
    ).toBe(running)
  })
})

describe('sign-in progress steps', () => {
  it('reports which states are running', () => {
    expect(isSignInActive(idleSignInProgress)).toBe(false)
    expect(isSignInActive(runEvents(startLogin))).toBe(true)
    expect(
      isSignInActive(runEvents(startLogin, { kind: 'fail', attempt: 1 })),
    ).toBe(false)
  })

  it('maps each phase to its step', () => {
    expect(signInStepIndex('deriving_key')).toBe(0)
    expect(signInStepIndex('registering_session')).toBe(1)
    expect(signInStepIndex('legacy_retry')).toBe(1)
    expect(signInStepIndex('completing')).toBe(2)
  })

  it('names the legacy retry and the account creation steps', () => {
    expect(signInStepLabels('login', 'legacy_retry')[1]).toBe(
      'Retrying with your previous account key',
    )
    expect(signInStepLabels('login', 'registering_session')[1]).toBe(
      'Registering this session with Spacewave',
    )
    expect(signInStepLabels('create', 'registering_session')[1]).toBe(
      'Creating your account',
    )
  })
})
