// SignInFlow names the password flow that a sign-in attempt runs: logging in
// to an existing account or creating a new one.
export type SignInFlow = 'login' | 'create'

// ActiveSignInPhase names a phase of a running password attempt. The attempt
// enters deriving_key when its request starts, because the provider derives
// the password key before it sends anything to the cloud.
export type ActiveSignInPhase =
  | 'deriving_key'
  | 'registering_session'
  | 'legacy_retry'
  | 'completing'

// ReportedSignInPhase names a phase that the caller of a password request can
// report while the request runs.
export type ReportedSignInPhase = Exclude<ActiveSignInPhase, 'deriving_key'>

// SignInProgressReporter reports that the running password request reached a
// later phase. A report for a finished, failed, or superseded attempt, or for
// a phase the attempt already passed, changes nothing.
export type SignInProgressReporter = (phase: ReportedSignInPhase) => void

// ActiveSignInProgress is a password attempt that is still running. startedAt
// and phaseStartedAt are epoch milliseconds.
export interface ActiveSignInProgress {
  state: ActiveSignInPhase
  attempt: number
  flow: SignInFlow
  startedAt: number
  phaseStartedAt: number
}

// SignInProgress is the state machine of the form's password attempt.
export type SignInProgress =
  | { state: 'idle' }
  | ActiveSignInProgress
  | {
      state: 'error'
      attempt: number
      flow: SignInFlow
      failedPhase: ActiveSignInPhase
    }

// SignInProgressEvent drives reduceSignInProgress. Every event of a running
// attempt carries that attempt's number, and at is epoch milliseconds.
export type SignInProgressEvent =
  | { kind: 'start'; attempt: number; flow: SignInFlow; at: number }
  | { kind: 'report'; attempt: number; phase: ReportedSignInPhase; at: number }
  | { kind: 'fail'; attempt: number }
  | { kind: 'finish'; attempt: number }
  | { kind: 'dismiss' }

// idleSignInProgress is the state before any attempt and after one finishes.
export const idleSignInProgress: SignInProgress = { state: 'idle' }

// phaseOrder ranks the active phases; an attempt only moves forward.
const phaseOrder: Record<ActiveSignInPhase, number> = {
  deriving_key: 0,
  registering_session: 1,
  legacy_retry: 2,
  completing: 3,
}

// isSignInActive reports whether progress is a running attempt.
export function isSignInActive(
  progress: SignInProgress,
): progress is ActiveSignInProgress {
  return progress.state !== 'idle' && progress.state !== 'error'
}

// reduceSignInProgress applies one event to the password attempt state. A
// start begins a new attempt from idle or error. Report, fail, and finish
// apply only to the running attempt with the same number, so a late callback
// from an earlier attempt cannot move the card. Dismiss clears a failure once
// the user edits the form.
export function reduceSignInProgress(
  progress: SignInProgress,
  event: SignInProgressEvent,
): SignInProgress {
  switch (event.kind) {
    case 'start':
      if (isSignInActive(progress)) return progress
      return {
        state: 'deriving_key',
        attempt: event.attempt,
        flow: event.flow,
        startedAt: event.at,
        phaseStartedAt: event.at,
      }
    case 'report':
      if (!isSignInActive(progress) || progress.attempt !== event.attempt) {
        return progress
      }
      if (phaseOrder[event.phase] <= phaseOrder[progress.state]) {
        return progress
      }
      return { ...progress, state: event.phase, phaseStartedAt: event.at }
    case 'fail':
      if (!isSignInActive(progress) || progress.attempt !== event.attempt) {
        return progress
      }
      return {
        state: 'error',
        attempt: progress.attempt,
        flow: progress.flow,
        failedPhase: progress.state,
      }
    case 'finish':
      if (!isSignInActive(progress) || progress.attempt !== event.attempt) {
        return progress
      }
      return idleSignInProgress
    case 'dismiss':
      return progress.state === 'error' ? idleSignInProgress : progress
  }
}

// signInStepLabels returns the three steps a flow shows on its progress card.
// The second step names the legacy key retry while that retry runs.
export function signInStepLabels(
  flow: SignInFlow,
  phase: ActiveSignInPhase,
): [string, string, string] {
  if (flow === 'create') {
    return [
      'Deriving your key on this device',
      'Creating your account',
      'Opening your first session',
    ]
  }
  return [
    'Deriving your key on this device',
    phase === 'legacy_retry'
      ? 'Retrying with your previous account key'
      : 'Registering this session with Spacewave',
    'Opening your session',
  ]
}

// signInStepIndex returns the index of the step that a phase shows as active.
export function signInStepIndex(phase: ActiveSignInPhase): number {
  switch (phase) {
    case 'deriving_key':
      return 0
    case 'registering_session':
    case 'legacy_retry':
      return 1
    case 'completing':
      return 2
  }
}
