import type { Execution } from '@go/github.com/s4wave/spacewave/forge/execution/execution.pb.js'
import type { Pass } from '@go/github.com/s4wave/spacewave/forge/pass/pass.pb.js'

import { waitingText } from './forge-execution-waiting.js'
import {
  describeResult,
  forgeIsComplete,
  forgeOutcome,
} from './forge-status.js'
import type { ForgeSetRow } from './ForgeSetList.js'
import type { ForgeClusterExecutionSnapshot } from './useForgeClusterSnapshot.js'

// comparePasses orders passes newest first: by nonce, then by time.
export function comparePasses(
  a: ForgeSetRow<Pass>,
  b: ForgeSetRow<Pass>,
): number {
  const aNonce = a.value.passNonce ?? 0n
  const bNonce = b.value.passNonce ?? 0n
  if (aNonce !== bNonce) return bNonce > aNonce ? 1 : -1
  return (
    (b.value.timestamp?.getTime() ?? 0) - (a.value.timestamp?.getTime() ?? 0)
  )
}

// currentPass is the pass still working, or else the newest one.
export function currentPass(
  passes: ForgeSetRow<Pass>[],
): ForgeSetRow<Pass> | null {
  const sorted = passes.toSorted(comparePasses)
  return (
    sorted.find((p) => !forgeIsComplete('pass', p.value.passState)) ??
    sorted[0] ??
    null
  )
}

// executionLine is an execution's second line: what blocks it, why it
// failed, or which pass it ran in.
export function executionLine(e: Execution): { text: string; alert: boolean } {
  const waiting = waitingText(e.waiting)
  if (waiting) return { text: waiting, alert: false }
  if (
    forgeIsComplete('execution', e.executionState) &&
    forgeOutcome(e.result) === 'failed'
  ) {
    return { text: describeResult(e.result), alert: true }
  }
  const lines = e.logEntries?.length ?? 0
  return {
    text: lines ? `${lines} log line${lines === 1 ? '' : 's'}` : 'No log yet',
    alert: false,
  }
}

// compareRuns orders runs newest first.
export function compareRuns(
  a: ForgeClusterExecutionSnapshot,
  b: ForgeClusterExecutionSnapshot,
): number {
  return (b.data.timestamp?.getTime() ?? 0) - (a.data.timestamp?.getTime() ?? 0)
}
