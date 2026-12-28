import { describe, expect, it } from 'vitest'

import {
  FlowgraphRunState as S,
  type FlowgraphRun,
  type FlowgraphRunSummary,
} from '@s4wave/sdk/flowgraph/flowgraph.pb.js'

import {
  nodeRuns,
  pickedRunKey,
  runActions,
  summarizeRun,
  togglePick,
} from './flowgraphRuns.js'

// act is one activation of nodeId, done with output or still running.
const act = (nodeId: string, output: string | null) => ({
  nodeId,
  taskKey: `t/${nodeId}`,
  done: output !== null,
  output: output ?? '',
})

describe('nodeRuns', () => {
  it('derives each reached node phase from the run', () => {
    const run: FlowgraphRun = {
      state: S.RUNNING,
      activations: [act('a', 'out'), act('b', null), act('b', 'out')],
      arrivals: [{ nodeId: 'c', port: 'in' }],
      pausedBranches: [{ nodeId: 'd', reason: 'bound' }],
    }
    const nodes = nodeRuns(run)
    expect(nodes.get('a')?.phase).toBe('done')
    expect(nodes.get('b')?.phase).toBe('running')
    expect(nodes.get('b')?.running).toBe(1)
    expect(nodes.get('c')?.phase).toBe('waiting')
    expect(nodes.get('d')).toMatchObject({ phase: 'paused', reason: 'bound' })
    expect(nodes.has('e')).toBe(false)
  })

  it('keeps the last finished activation of a standing run', () => {
    const nodes = nodeRuns({
      state: S.RUNNING,
      standing: true,
      settled: { a: act('a', 'out'), b: act('b', 'out') },
      activations: [act('b', null)],
      visits: { a: { count: 3 }, b: { count: 2 } },
    })
    expect(nodes.get('a')).toMatchObject({
      phase: 'done',
      settled: { taskKey: 't/a' },
      activations: [],
    })
    expect(nodes.get('b')?.phase).toBe('running')
  })

  it('shows unrouted work of a cancelled run as cancelled', () => {
    const nodes = nodeRuns({
      state: S.CANCELLED,
      activations: [act('a', 'out'), act('b', null)],
      arrivals: [{ nodeId: 'c', port: 'in' }],
    })
    expect(nodes.get('a')?.phase).toBe('done')
    expect(nodes.get('b')?.phase).toBe('cancelled')
    expect(nodes.get('c')?.phase).toBe('cancelled')
  })
})

describe('runActions', () => {
  // The table mirrors CancelRun and ResumeRun in sdk/flowgraph/run/run.go.
  const cases: [string, FlowgraphRunSummary, boolean, boolean][] = [
    ['running', { state: S.RUNNING }, true, false],
    [
      'running with a paused branch',
      { state: S.RUNNING, pausedBranches: 1 },
      true,
      true,
    ],
    ['standing', { state: S.RUNNING, standing: true }, false, false],
    ['paused', { state: S.PAUSED }, true, true],
    ['standing and paused', { state: S.PAUSED, standing: true }, false, true],
    ['complete', { state: S.COMPLETE }, false, false],
    ['cancelled', { state: S.CANCELLED }, false, false],
    ['unknown', {}, false, false],
  ]
  it.each(cases)(
    'offers the accepted controls for a %s run',
    (_, run, cancel, resume) => {
      expect(runActions(run, 0n)).toEqual({ cancel, resume, move: false })
    },
  )

  it('offers to move a standing run that an edit left behind', () => {
    const run = { state: S.RUNNING, standing: true, flowgraphRevision: 3n }
    expect(runActions(run, 8n).move).toBe(true)
    expect(runActions(run, 3n).move).toBe(false)
    // An ordinary run keeps the revision it started on.
    expect(runActions({ ...run, standing: false }, 8n).move).toBe(false)
  })
})

describe('run pick', () => {
  const runs: FlowgraphRunSummary[] = [{ runKey: 'new' }, { runKey: 'old' }]

  it('follows the newest run until another is pressed or it is hidden', () => {
    let pick = { kind: 'latest' } as Parameters<typeof togglePick>[0]
    expect(pickedRunKey(pick, runs)).toBe('new')
    expect(pickedRunKey(pick, [{ runKey: 'newer' }, ...runs])).toBe('newer')
    pick = togglePick(pick, runs, 'old')
    expect(pickedRunKey(pick, [{ runKey: 'newer' }, ...runs])).toBe('old')
    pick = togglePick(pick, runs, 'old')
    expect(pickedRunKey(pick, runs)).toBeNull()
    pick = togglePick(pick, runs, 'new')
    expect(pick).toEqual({ kind: 'latest' })
  })

  it('shows no run for a graph without runs', () => {
    expect(pickedRunKey({ kind: 'latest' }, [])).toBeNull()
  })
})

describe('summarizeRun', () => {
  it('names the first paused branch reason when the run has none', () => {
    const s = summarizeRun('k', {
      state: S.RUNNING,
      pausedBranches: [{ nodeId: 'd', reason: 'bound' }],
      activations: [act('a', null)],
    })
    expect(s).toMatchObject({
      pausedBranches: 1,
      pauseReason: 'bound',
      running: 1,
    })
  })
})
