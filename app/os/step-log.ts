import { useEffect, useReducer, useRef } from 'react'

import type {
  BuildLogLine,
  WatchBuildTaskLogsResponse,
} from '@go/github.com/s4wave/spacewave/os/build/service/service.pb.js'
import type { OSBuildService } from '@go/github.com/s4wave/spacewave/os/build/service/service_srpc.pb.js'

/** TaskLogSource streams one run step's log lines; the build service is one. */
export type TaskLogSource = Pick<OSBuildService, 'WatchBuildTaskLogs'>

/** StepLogRef names the step whose log a StepLog follows. */
export interface StepLogRef {
  runId: string
  childSpaceId: string
  taskName: string
}

// maxLines bounds the lines a StepLog keeps; older lines drop first, so a
// long build costs at most this many rows in memory and in the DOM.
export const maxLines = 2000

/**
 * StepLogState is one step log's follow: opening its stream, live, ended
 * with the step, or stopped by an error. nextSeq resumes a retry strictly
 * after the last line kept, so no line shows twice.
 */
export interface StepLogState {
  phase: 'opening' | 'live' | 'ended' | 'failed'
  lines: BuildLogLine[]
  nextSeq: bigint
  // dropped counts lines this view discarded to stay within maxLines.
  dropped: number
  truncated: boolean
  error?: string
  // attempt changes on each retry, which reopens the stream.
  attempt: number
}

/** StepLogEvent is what the stream and the person do to a step log. */
export type StepLogEvent =
  | { type: 'frame'; frame: WatchBuildTaskLogsResponse }
  | { type: 'ended' }
  | { type: 'failed'; message: string }
  | { type: 'retry' }

/** initialStepLog is a step log before its stream answers. */
export const initialStepLog: StepLogState = {
  phase: 'opening',
  lines: [],
  nextSeq: 0n,
  dropped: 0,
  truncated: false,
  attempt: 0,
}

/** stepLogReducer folds stream frames and retries into a step log. */
export function stepLogReducer(s: StepLogState, e: StepLogEvent): StepLogState {
  switch (e.type) {
    case 'frame': {
      const f = e.frame
      // Keep only lines past the last one kept; a resumed stream never
      // repeats, but the guard keeps the order if it did.
      const fresh = (f.lines ?? []).filter((l) => (l.seq ?? 0n) > s.nextSeq)
      const all = fresh.length ? [...s.lines, ...fresh] : s.lines
      const over = Math.max(0, all.length - maxLines)
      const next = f.nextSeq ?? 0n
      return {
        ...s,
        phase: 'live',
        lines: over ? all.slice(over) : all,
        dropped: s.dropped + over,
        nextSeq: next > s.nextSeq ? next : s.nextSeq,
        truncated: s.truncated || !!f.truncated,
        error: undefined,
      }
    }
    case 'ended':
      return { ...s, phase: 'ended' }
    case 'failed':
      return { ...s, phase: 'failed', error: e.message }
    case 'retry':
      return {
        ...s,
        phase: 'opening',
        error: undefined,
        attempt: s.attempt + 1,
      }
  }
}

/**
 * useStepLog follows one step's log while mounted: one WatchBuildTaskLogs
 * stream, resumed after the last line on retry. The service pushes each
 * new batch as the run's child World changes; nothing polls.
 */
export function useStepLog(source: TaskLogSource, ref: StepLogRef) {
  const [state, dispatch] = useReducer(stepLogReducer, initialStepLog)
  // seqRef is the last line this follow received; a retry resumes after
  // it. The stream loop writes it, never render.
  const seqRef = useRef(0n)
  const { runId, childSpaceId, taskName } = ref
  useEffect(() => {
    // stopped is set by cleanup; a stopped follow dispatches nothing more.
    let stopped = false
    const abort = new AbortController()
    void (async () => {
      try {
        const stream = source.WatchBuildTaskLogs(
          {
            runId,
            childSpaceId,
            taskName,
            afterSeq: seqRef.current,
            follow: true,
            includeFinalTail: true,
          },
          abort.signal,
        )
        for await (const frame of stream) {
          if (stopped) return
          const next = frame.nextSeq ?? 0n
          if (next > seqRef.current) seqRef.current = next
          dispatch({ type: 'frame', frame })
        }
        if (stopped) return
        dispatch({ type: 'ended' })
      } catch (err) {
        if (stopped) return
        dispatch({
          type: 'failed',
          message: err instanceof Error ? err.message : String(err),
        })
      }
    })()
    return () => {
      stopped = true
      abort.abort()
    }
  }, [source, runId, childSpaceId, taskName, state.attempt])
  return { state, retry: () => dispatch({ type: 'retry' }) }
}
