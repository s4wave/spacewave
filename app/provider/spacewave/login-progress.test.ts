import { describe, expect, it } from 'vitest'

import { LoginAccountPhase } from '@s4wave/sdk/provider/spacewave/spacewave.pb.js'
import {
  idleSignInProgress,
  reduceSignInProgress,
  type SignInProgress,
} from '@s4wave/web/ui/credential/sign-in-progress.js'
import type { SignInProgressReporter } from '@s4wave/web/ui/login-form.js'

import { reportLoginAccountPhase } from './login-progress.js'

// cardStates returns the states the sign-in card passes through when a login
// started at time 0 streams phases, one per millisecond.
function cardStates(phases: LoginAccountPhase[]): string[] {
  let progress: SignInProgress = reduceSignInProgress(idleSignInProgress, {
    kind: 'start',
    attempt: 1,
    flow: 'login',
    at: 0,
  })
  const states = [progress.state]
  let at = 0
  const report: SignInProgressReporter = (phase) => {
    at++
    progress = reduceSignInProgress(progress, {
      kind: 'report',
      attempt: 1,
      phase,
      at,
    })
    states.push(progress.state)
  }
  for (const phase of phases) {
    reportLoginAccountPhase(report, phase)
  }
  return states
}

describe('reportLoginAccountPhase', () => {
  it('moves the card through the phases of a login', () => {
    expect(
      cardStates([
        LoginAccountPhase.LoginAccountPhase_DERIVING_KEY,
        LoginAccountPhase.LoginAccountPhase_REGISTERING_SESSION,
        LoginAccountPhase.LoginAccountPhase_LOADING_ACCOUNT,
      ]),
    ).toEqual(['deriving_key', 'registering_session', 'completing'])
  })

  it('shows the legacy key retry between registration and loading', () => {
    expect(
      cardStates([
        LoginAccountPhase.LoginAccountPhase_DERIVING_KEY,
        LoginAccountPhase.LoginAccountPhase_REGISTERING_SESSION,
        LoginAccountPhase.LoginAccountPhase_LEGACY_RETRY,
        LoginAccountPhase.LoginAccountPhase_LOADING_ACCOUNT,
      ]),
    ).toEqual([
      'deriving_key',
      'registering_session',
      'legacy_retry',
      'completing',
    ])
  })

  it('reports nothing for a phase the card does not show', () => {
    expect(
      cardStates([
        LoginAccountPhase.LoginAccountPhase_DERIVING_KEY,
        LoginAccountPhase.LoginAccountPhase_UNKNOWN,
      ]),
    ).toEqual(['deriving_key'])
  })
})
