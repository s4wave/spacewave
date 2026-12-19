// The build run viewer from a writer of the parent Space: the record read,
// the parent Space reached, the run's phase and the verified files. The
// names match phaseLabel in build-run.ts.

type RunRecord = {
  rec: string
  parent: string
  run: string
  verified: boolean
  watch: string
  req: string
  files: string
}

/** title names the build run viewer's chart. */
export const title = 'Build run viewer: record, parent Space, run phase'

// A missing record and one that fails its checks both offer nothing.
const records: Record<string, string> = {
  loading: 'Reading run record',
  missing: 'Run record refused',
  foreign: 'Run record refused',
}

// The phases that end a run without outputs draw as one state: this viewer
// offers nothing in any of them, and each names its reason on screen.
const runs: Record<string, string> = {
  planned: 'Build planned',
  running: 'Building',
  verifying: 'Verifying outputs',
  failed: 'Build ended',
  canceled: 'Build canceled',
  denied: 'Build ended',
  lost: 'Build ended',
  stale: 'Build ended',
}

// quiet are states with no live run, where a parent Space closing or
// coming back changes no press.
const quiet = new Set([
  'Build planned',
  'Build ended',
  'Build canceled',
  'Build succeeded',
])

/**
 * state names what the writer sees: the record first, then whether the
 * parent Space answers, then the run's phase.
 */
export const state = (v: RunRecord) => {
  if (records[v.rec]) return records[v.rec]
  if (v.rec === 'canceled') return 'Build canceled'
  if (v.parent === 'pending') return 'Reading build'
  if (v.parent === 'down') return 'Build unreachable'
  if (v.req === 'cancel') return 'Canceling build'
  if (v.run === 'unknown')
    return v.watch === 'lost' ? 'Build unreachable' : 'Reading build'
  if (v.run === 'succeeded')
    return v.verified ? 'Build succeeded' : 'Verifying outputs'
  return runs[v.run] ?? v.run
}

const pressed: Record<string, string> = {
  Cancel: 'Cancel build',
  Reconnect: 'Reconnect',
  RecordCanceled: 'canceled elsewhere',
  ParentGone: 'parent Space closed',
  ParentBack: 'parent Space back',
  WatchLost: 'watch lost',
}

/** step labels an arrow with the press or event behind it. */
export const step = (action: string, from: RunRecord, to: RunRecord) => {
  if (state(from) === state(to)) return null
  const parentStep = action === 'ParentGone' || action === 'ParentBack'
  if (parentStep && (quiet.has(state(from)) || quiet.has(state(to))))
    return null
  if (action === 'RecordCanceled' && quiet.has(state(from))) return null
  // A parent Space that comes back reads the build again first; a cancel
  // press in flight shows Canceling until the run reports its phase.
  if (action === 'ParentBack' && state(to) !== 'Reading build') return null
  if (state(from) === 'Canceling build' && action !== 'CancelAnswer')
    return null
  if (
    action === 'CancelAnswer' &&
    !['Building', 'Build canceled'].includes(state(to))
  )
    return null
  if (action === 'ReadRecord') return 'record read'
  if (action === 'Mount') return to.parent === 'up' ? 'reached' : 'unreachable'
  if (action === 'CancelAnswer') return 'answered'
  if (action === 'Watch')
    return to.run === from.run ? 'verified' : `run ${to.run}`
  return pressed[action] ?? null
}
