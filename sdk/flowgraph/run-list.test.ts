import { describe, expect, it } from 'vitest'

import {
  FlowgraphRunState,
  type FlowgraphRunSummary,
  type WatchFlowgraphRunsResponse,
} from './flowgraph.pb.js'
import { applyRunsChange } from './run-list.js'

// run is a summary started at second s.
const run = (
  key: string,
  s: number,
  state = FlowgraphRunState.FLOWGRAPH_RUN_STATE_RUNNING,
): FlowgraphRunSummary => ({
  runKey: key,
  state,
  startedAt: new Date(s * 1000),
})

const keys = (runs: FlowgraphRunSummary[] | undefined) =>
  (runs ?? []).map((r) => r.runKey)

describe('applyRunsChange', () => {
  it('folds the server diffs into the newest-first list', () => {
    const changes: WatchFlowgraphRunsResponse[] = [
      {
        body: { case: 'reset', value: { runs: [run('b', 2), run('a', 1)] } },
        total: 2,
      },
      // A new run arrives as an upsert, since the older rows kept their order.
      { body: { case: 'upsert', value: run('c', 3) }, total: 3 },
      {
        body: {
          case: 'upsert',
          value: run('b', 2, FlowgraphRunState.FLOWGRAPH_RUN_STATE_COMPLETE),
        },
        total: 3,
      },
      { body: { case: 'removed', value: 'a' }, total: 3 },
    ]
    let list = null
    for (const change of changes) list = applyRunsChange(list, change)
    expect(keys(list?.runs)).toEqual(['c', 'b'])
    expect(list?.runs?.[1].state).toBe(
      FlowgraphRunState.FLOWGRAPH_RUN_STATE_COMPLETE,
    )
    expect(list?.total).toBe(3)
  })

  it('inserts an older run after the newer ones', () => {
    let list = applyRunsChange(null, {
      body: { case: 'reset', value: { runs: [run('c', 3), run('a', 1)] } },
    })
    list = applyRunsChange(list, {
      body: { case: 'upsert', value: run('b', 2) },
    })
    list = applyRunsChange(list, {
      body: { case: 'upsert', value: run('z', 0) },
    })
    expect(keys(list.runs)).toEqual(['c', 'b', 'a', 'z'])
  })
})
