import {
  FlowgraphRunState,
  type FlowgraphActivation,
  type FlowgraphRun,
  type FlowgraphRunList,
} from '@s4wave/sdk/flowgraph/flowgraph.pb.js'

import {
  summarizeRun,
  type RunPick,
} from '@s4wave/app/flowgraph/flowgraphRuns.js'

// FlowgraphRunsFixture is the run side of one fixture state: the list, the
// run each key shows, and the first pick.
export interface FlowgraphRunsFixture {
  list: FlowgraphRunList | null
  error: string | null
  pick: RunPick
  runs: Record<string, FlowgraphRun>
  runError: string | null
}

// at is a fixed demonstration time, minutes after 14:00 on Oct 6, 2026 UTC.
const at = (minutes: number, seconds = 0) =>
  new Date(Date.UTC(2026, 9, 6, 14, minutes, seconds))

// act is one activation of a docPipeline Step.
function act(
  nodeId: string,
  n: number,
  output: string | null,
  key = '',
): FlowgraphActivation {
  return {
    nodeId,
    taskKey: `forge/job/doc-run/${nodeId}-${n}`,
    done: output !== null,
    output: output ?? '',
    key,
  }
}

// S shortens the run state names.
const S = FlowgraphRunState

// docRuns are four runs of docPipeline, newest first: one running, one
// paused at the summary's bound, one complete at the older revision, and one
// cancelled. Demonstration data.
function docRuns(): Record<string, FlowgraphRun> {
  const base = { flowgraphKey: 'doc-pipeline', flowgraphRevision: 2n }
  return {
    'flowgraph-run/doc-run-4': {
      ...base,
      state: S.RUNNING,
      startedAt: at(42, 10),
      activations: [
        act('extract', 1, 'doc'),
        act('title', 1, 'title'),
        act('summarize', 1, null),
      ],
      arrivals: [{ nodeId: 'render', port: 'title' }],
    },
    'flowgraph-run/doc-run-3': {
      ...base,
      state: S.PAUSED,
      startedAt: at(31, 2),
      activations: [
        act('extract', 1, 'doc'),
        act('title', 1, 'title'),
        act('summarize', 1, 'summary'),
        act('summarize', 2, 'summary'),
        act('summarize', 3, 'summary'),
      ],
      pausedBranches: [
        {
          nodeId: 'summarize',
          key: '',
          reason: 'Reached its bound of 3 activations in one run.',
        },
      ],
      visits: { summarize: { count: 3, spend: 4120n } },
    },
    'flowgraph-run/doc-run-2': {
      ...base,
      flowgraphRevision: 1n,
      state: S.COMPLETE,
      startedAt: at(12, 0),
      settledAt: at(12, 48),
      activations: [
        act('extract', 1, 'doc'),
        act('title', 1, 'title'),
        act('summarize', 1, 'summary'),
        act('render', 1, 'html'),
      ],
    },
    'flowgraph-run/doc-run-1': {
      ...base,
      flowgraphRevision: 1n,
      state: S.CANCELLED,
      startedAt: at(3, 30),
      settledAt: at(4, 2),
      activations: [act('extract', 1, 'doc'), act('title', 1, 'title')],
    },
  }
}

// runList lists runs newest first, as WatchFlowgraphRuns sends them.
function runList(runs: Record<string, FlowgraphRun>): FlowgraphRunList {
  const rows = Object.entries(runs).map(([k, r]) => summarizeRun(k, r))
  return { runs: rows, total: rows.length }
}

// withRuns is a fixture over docRuns showing pick.
function withRuns(pick: RunPick): FlowgraphRunsFixture {
  const runs = docRuns()
  return { list: runList(runs), error: null, pick, runs, runError: null }
}

// noRuns is a graph that has not run yet.
export function noRuns(): FlowgraphRunsFixture {
  return {
    list: { runs: [], total: 0 },
    error: null,
    pick: { kind: 'latest' },
    runs: {},
    runError: null,
  }
}

// RUN_FIXTURES are the run states the fixture page renders, by name.
export const RUN_FIXTURES: Record<string, () => FlowgraphRunsFixture> = {
  'run-running': () => withRuns({ kind: 'latest' }),
  'run-paused': () =>
    withRuns({ kind: 'run', runKey: 'flowgraph-run/doc-run-3' }),
  'run-complete': () =>
    withRuns({ kind: 'run', runKey: 'flowgraph-run/doc-run-2' }),
  'run-cancelled': () =>
    withRuns({ kind: 'run', runKey: 'flowgraph-run/doc-run-1' }),
  'run-hidden': () => withRuns({ kind: 'none' }),
  'run-many': () => {
    const f = withRuns({ kind: 'latest' })
    f.list = { ...f.list, total: 132 }
    return f
  },
  'run-unreadable': () => {
    const f = withRuns({ kind: 'run', runKey: 'flowgraph-run/doc-run-2' })
    f.runs = {}
    f.runError = 'block not found'
    return f
  },
  'runs-failed': () => ({
    ...noRuns(),
    list: null,
    error: 'the Flowgraph Resource closed',
  }),
}
