import type {
  FlowgraphRunList,
  FlowgraphRunSummary,
  WatchFlowgraphRunsResponse,
} from './flowgraph.pb.js'

/**
 * applyRunsChange folds one WatchFlowgraphRuns message into the list the
 * stream has built so far. The list stays newest first: a reset replaces it,
 * an upsert replaces the run's row or inserts a new run by its start time,
 * and a removal drops the run's row. total follows the message. A message
 * before the first reset applies to an empty list.
 */
export function applyRunsChange(
  list: FlowgraphRunList | null,
  change: WatchFlowgraphRunsResponse,
): FlowgraphRunList {
  const runs = list?.runs ?? []
  const total = change.total ?? 0
  const body = change.body
  switch (body?.case) {
    case 'reset':
      return { runs: body.value.runs ?? [], total }
    case 'upsert':
      return { runs: upsertRun(runs, body.value), total }
    case 'removed':
      return { runs: runs.filter((r) => r.runKey !== body.value), total }
    default:
      return { runs, total }
  }
}

// upsertRun replaces run's row, or inserts it before the first older run.
function upsertRun(
  runs: FlowgraphRunSummary[],
  run: FlowgraphRunSummary,
): FlowgraphRunSummary[] {
  const at = runs.findIndex((r) => r.runKey === run.runKey)
  if (at >= 0) return runs.map((r, i) => (i === at ? run : r))
  const started = startedMs(run)
  const before = runs.findIndex((r) => startedMs(r) < started)
  const next = runs.slice()
  next.splice(before < 0 ? runs.length : before, 0, run)
  return next
}

// startedMs is a run's start in Unix milliseconds, zero when unset.
function startedMs(run: FlowgraphRunSummary): number {
  return run.startedAt?.getTime() ?? 0
}
