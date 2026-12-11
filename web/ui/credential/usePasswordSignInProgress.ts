import { useCallback, useReducer, useRef } from 'react'

import {
  idleSignInProgress,
  reduceSignInProgress,
  type SignInFlow,
  type SignInProgressReporter,
} from '@s4wave/web/ui/credential/sign-in-progress.js'

// PasswordSignInAttempt drives the progress of one numbered password attempt.
// Its callbacks change nothing once a later attempt begins.
export interface PasswordSignInAttempt {
  // start enters key derivation for flow.
  start: (flow: SignInFlow) => void
  // report moves the attempt to a later phase the caller observed.
  report: SignInProgressReporter
  // fail ends the attempt in the error state.
  fail: () => void
  // finish returns a running attempt to idle.
  finish: () => void
}

// usePasswordSignInProgress holds the password attempt state machine. begin
// numbers a new attempt and returns callbacks bound to it, and dismiss clears
// a failed attempt once the user edits the form.
export function usePasswordSignInProgress() {
  const [progress, dispatch] = useReducer(
    reduceSignInProgress,
    idleSignInProgress,
  )
  const attemptRef = useRef(0)

  const begin = useCallback((): PasswordSignInAttempt => {
    const attempt = ++attemptRef.current
    return {
      start: (flow) =>
        dispatch({ kind: 'start', attempt, flow, at: Date.now() }),
      report: (phase) =>
        dispatch({ kind: 'report', attempt, phase, at: Date.now() }),
      fail: () => dispatch({ kind: 'fail', attempt }),
      finish: () => dispatch({ kind: 'finish', attempt }),
    }
  }, [])
  const dismiss = useCallback(() => dispatch({ kind: 'dismiss' }), [])

  return { progress, begin, dismiss }
}
