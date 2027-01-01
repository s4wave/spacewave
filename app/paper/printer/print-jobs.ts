import {
  JobState,
  type PrintProgress,
} from '@go/github.com/s4wave/spacewave/paper/printer/printer.pb.js'

import type { PaperChip } from '../paper-path.js'

/** PrintJobRow is one document this viewer sent, by its last report. */
export interface PrintJobRow {
  id: number
  name: string
  state: JobState
  detail?: string
}

/** PrintJobsAction changes the list of documents. */
export type PrintJobsAction =
  | { type: 'add'; id: number; name: string }
  | { type: 'report'; id: number; progress: PrintProgress }
  | { type: 'fail'; id: number; message: string }

/** isJobOver reports whether a job's state is its last. */
export function isJobOver(state: JobState): boolean {
  return (
    state === JobState.COMPLETED ||
    state === JobState.CANCELED ||
    state === JobState.FAILED
  )
}

/** printJobsReducer keeps the newest document first. A finished job stays so. */
export function printJobsReducer(
  jobs: PrintJobRow[],
  action: PrintJobsAction,
): PrintJobRow[] {
  if (action.type === 'add') {
    return [
      { id: action.id, name: action.name, state: JobState.UNKNOWN },
      ...jobs,
    ]
  }
  return jobs.map((job) => {
    if (job.id !== action.id || isJobOver(job.state)) return job
    return action.type === 'fail'
      ? { ...job, state: JobState.FAILED, detail: action.message }
      : {
          ...job,
          state: action.progress.state ?? JobState.UNKNOWN,
          detail: action.progress.detail,
        }
  })
}

/** describeJob names a job's state. */
export function describeJob(state: JobState): PaperChip {
  switch (state) {
    case JobState.UNKNOWN:
      return { label: 'Connecting', tone: 'neutral' }
    case JobState.READY:
      return { label: 'Sending', tone: 'info' }
    case JobState.QUEUED:
      return { label: 'Waiting', tone: 'neutral' }
    case JobState.PRINTING:
      return { label: 'Printing', tone: 'info' }
    case JobState.STOPPED:
      return { label: 'Needs attention', tone: 'warning' }
    case JobState.COMPLETED:
      return { label: 'Printed', tone: 'success' }
    case JobState.CANCELED:
      return { label: 'Canceled', tone: 'neutral' }
    case JobState.FAILED:
      return { label: 'Failed', tone: 'error' }
  }
}
