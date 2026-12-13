import { State as ExecutionState } from '@go/github.com/s4wave/spacewave/forge/execution/execution.pb.js'
import { State as JobState } from '@go/github.com/s4wave/spacewave/forge/job/job.pb.js'
import { State as PassState } from '@go/github.com/s4wave/spacewave/forge/pass/pass.pb.js'
import { State as TaskState } from '@go/github.com/s4wave/spacewave/forge/task/task.pb.js'
import type { Result } from '@go/github.com/s4wave/spacewave/forge/value/value.pb.js'

// ForgeKind names the Forge records that carry a lifecycle state.
export type ForgeKind = 'job' | 'task' | 'pass' | 'execution'

// stateLabels words each record's lifecycle state for its badge, in the
// person's words. StateBadge takes its tone from these words: Running and
// Checking are active, Retrying and Failed need attention, Succeeded,
// Canceled and Complete have ended, and the rest wait.
const stateLabels: Record<ForgeKind, Record<number, string>> = {
  job: {
    [JobState.JobState_UNKNOWN]: 'Not started',
    [JobState.JobState_PENDING]: 'Waiting',
    [JobState.JobState_RUNNING]: 'Running',
    [JobState.JobState_COMPLETE]: 'Complete',
  },
  task: {
    [TaskState.TaskState_UNKNOWN]: 'Not started',
    [TaskState.TaskState_PENDING]: 'Waiting',
    [TaskState.TaskState_RUNNING]: 'Running',
    [TaskState.TaskState_CHECKING]: 'Checking',
    [TaskState.TaskState_COMPLETE]: 'Complete',
    [TaskState.TaskState_RETRY]: 'Retrying',
  },
  pass: {
    [PassState.PassState_UNKNOWN]: 'Not started',
    [PassState.PassState_PENDING]: 'Waiting',
    [PassState.PassState_RUNNING]: 'Running',
    [PassState.PassState_CHECKING]: 'Checking',
    [PassState.PassState_COMPLETE]: 'Complete',
    [PassState.PassState_CANCELING]: 'Canceling',
  },
  execution: {
    [ExecutionState.ExecutionState_UNKNOWN]: 'Not started',
    [ExecutionState.ExecutionState_PENDING]: 'Waiting',
    [ExecutionState.ExecutionState_RUNNING]: 'Running',
    [ExecutionState.ExecutionState_COMPLETE]: 'Complete',
    [ExecutionState.ExecutionState_CANCELING]: 'Canceling',
  },
}

// completeState is the state each kind ends in, where its result decides
// whether it succeeded, failed or was canceled.
const completeState: Record<ForgeKind, number> = {
  job: JobState.JobState_COMPLETE,
  task: TaskState.TaskState_COMPLETE,
  pass: PassState.PassState_COMPLETE,
  execution: ExecutionState.ExecutionState_COMPLETE,
}

// activeStates are the states in which a record is working now.
const activeStates: Record<ForgeKind, number[]> = {
  job: [JobState.JobState_RUNNING],
  task: [TaskState.TaskState_RUNNING, TaskState.TaskState_CHECKING],
  pass: [
    PassState.PassState_RUNNING,
    PassState.PassState_CHECKING,
    PassState.PassState_CANCELING,
  ],
  execution: [
    ExecutionState.ExecutionState_RUNNING,
    ExecutionState.ExecutionState_CANCELING,
  ],
}

// ForgeOutcome is how a completed record ended.
export type ForgeOutcome = 'succeeded' | 'failed' | 'canceled'

// forgeOutcome reads a result. A result with neither success nor
// cancellation failed, with or without an error message. No result is no
// outcome yet.
export function forgeOutcome(result?: Result): ForgeOutcome | null {
  if (!result) return null
  if (result.canceled) return 'canceled'
  if (result.success) return 'succeeded'
  return 'failed'
}

const outcomeLabels: Record<ForgeOutcome, string> = {
  succeeded: 'Succeeded',
  failed: 'Failed',
  canceled: 'Canceled',
}

// forgeStatusLabel words a record's state and result as one status: a
// completed record reads as its outcome, so a failed Job never reads as
// Complete.
export function forgeStatusLabel(
  kind: ForgeKind,
  state: number | undefined,
  result?: Result,
): string {
  const s = state ?? 0
  if (s === completeState[kind]) {
    const outcome = forgeOutcome(result)
    if (outcome) return outcomeLabels[outcome]
  }
  return stateLabels[kind][s] ?? 'Not started'
}

// forgeIsComplete reports whether a record reached its end state.
export function forgeIsComplete(kind: ForgeKind, state?: number): boolean {
  return (state ?? 0) === completeState[kind]
}

// forgeIsActive reports whether a record is working now.
export function forgeIsActive(kind: ForgeKind, state?: number): boolean {
  return activeStates[kind].includes(state ?? 0)
}

// describeResult words a result for a fact or a row's second line: the
// failure's own message when it has one.
export function describeResult(result?: Result): string {
  const outcome = forgeOutcome(result)
  if (!outcome) return 'No result yet'
  if (outcome === 'failed') return result?.failError || 'Failed'
  return outcomeLabels[outcome]
}
