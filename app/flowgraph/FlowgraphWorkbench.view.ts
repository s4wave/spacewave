// The Flowgraph viewer's runs, as drawn: the list, the shown run, and its
// presses.

type Workbench = {
  started: string[]
  state: Record<string, string>
  list: string
  pick: string
  read: string
  readFor: string
  pending: string
  refused: boolean
}

export const title = 'Flowgraph runs: list, shown run and its presses'

// RUN_STATE names a run's stored state as the strip does.
const RUN_STATE: Record<string, string> = {
  running: 'Running',
  paused: 'Paused, Resume and Cancel shown',
  complete: 'Settled run, no presses',
  cancelled: 'Settled run, no presses',
}

// shown is the run the canvas shows, as ShownRun picks it.
function shown(v: Workbench): string {
  if (v.pick !== 'latest') return v.pick
  if (v.list !== 'ready') return 'none'
  return [...v.started].sort().at(-1) ?? 'none'
}

// read is the shown run's watch, as Read keys it by run.
function read(v: Workbench): string {
  return v.readFor === shown(v) ? v.read : 'loading'
}

export const state = (v: Workbench) => {
  if (v.list === 'loading') return 'Loading runs'
  if (v.list === 'failed') return 'Could not read runs, Retry shown'
  if (v.started.length === 0) return 'No runs yet'
  const run = shown(v)
  if (run === 'none') return 'Runs listed, canvas shows the graph'
  if (read(v) === 'loading') return 'Loading the run'
  if (read(v) === 'failed') return 'Could not read the run, Retry shown'
  if (v.pending !== 'none') return 'Write in flight'
  return RUN_STATE[v.state[run] ?? ''] ?? 'Run shown'
}

export const step = (action: string, from: Workbench, to: Workbench) => {
  const a = state(from)
  const b = state(to)
  // A step that keeps the drawn state draws no edge.
  if (a === b) return null
  // Moving between runs is drawn only where it is the next step: the first
  // run starting, a press from the bare graph, and Hide from a settled run.
  if (action === 'Start') return a === 'No runs yet' ? 'a run starts' : null
  if (action === 'PickRun')
    return a === 'Runs listed, canvas shows the graph' ? 'presses a run' : null
  if (action === 'Hide')
    return a === 'Settled run, no presses' ? 'presses Hide run' : null
  // A watch failure is drawn where it first shows, not from every state.
  if (action === 'ListStep' && to.list === 'failed') {
    return a === 'Loading runs' ||
      a === 'No runs yet' ||
      a === 'Runs listed, canvas shows the graph'
      ? 'list fails'
      : null
  }
  if (action === 'ReadStep' && to.read === 'failed') {
    return a === 'Loading the run' || a === 'Running'
      ? 'run fails to load'
      : null
  }
  if (action === 'ReadStep' && b === 'Write in flight') return null
  if (action === 'Land')
    return to.refused ? 'refused, toast says why' : 'write lands'
  if (action === 'Press')
    return a.startsWith('Paused')
      ? 'presses Resume or Cancel run'
      : 'presses Cancel run'
  const named: Record<string, string> = {
    Move: 'the run moves on',
    ListStep: to.list === 'failed' ? 'list fails' : 'list loads',
    RetryList: 'presses Retry',
    ReadStep: to.read === 'failed' ? 'run fails to load' : 'run loads',
    RetryRun: 'presses Retry',
  }
  return named[action] ?? null
}
