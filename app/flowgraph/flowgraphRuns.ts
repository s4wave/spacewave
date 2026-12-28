import {
  FlowgraphRunState,
  type FlowgraphActivation,
  type FlowgraphRun,
  type FlowgraphRunSummary,
} from '@s4wave/sdk/flowgraph/flowgraph.pb.js'

// NodeRunPhase is what one node is doing in the shown run: paused on a
// failure, bound or gate; running an activation; done with every activation;
// holding inputs that have not started an activation; or stopped by a cancel.
export type NodeRunPhase =
  | 'paused'
  | 'running'
  | 'done'
  | 'waiting'
  | 'cancelled'

// NodeRun is one node's part in the shown run.
export interface NodeRun {
  phase: NodeRunPhase
  // activations are the node's activations in start order.
  activations: FlowgraphActivation[]
  // settled is the node's newest finished activation in a standing run, which
  // drops finished activations from its list.
  settled: FlowgraphActivation | null
  // running counts the activations whose outcome is not routed yet.
  running: number
  // reason says why the node paused, when it did.
  reason: string
  // spend is the spend the node's completed activations reported.
  spend: bigint
}

/**
 * nodeRuns derives each node's part in a run from the run's stored state: its
 * activations, paused branches, waiting arrivals and visits. A node the run
 * never reached has no entry. The run is the one owner of these facts, so the
 * canvas and inspector read them from here and never from a second copy.
 */
export function nodeRuns(run: FlowgraphRun): Map<string, NodeRun> {
  const out = new Map<string, NodeRun>()
  const entry = (nodeId: string): NodeRun => {
    let e = out.get(nodeId)
    if (!e) {
      e = {
        phase: 'done',
        activations: [],
        settled: null,
        running: 0,
        reason: '',
        spend: 0n,
      }
      out.set(nodeId, e)
    }
    return e
  }

  // Count each node's activations and the ones still running.
  for (const a of run.activations ?? []) {
    if (!a.nodeId) continue
    const e = entry(a.nodeId)
    e.activations.push(a)
    if (!a.done) e.running++
  }
  for (const [nodeId, a] of Object.entries(run.settled ?? {})) {
    entry(nodeId).settled = a
  }
  for (const [nodeId, v] of Object.entries(run.visits ?? {})) {
    entry(nodeId).spend = v.spend ?? 0n
  }

  // A paused branch names its node and reason; an older run names one node.
  const paused = new Map<string, string>()
  for (const b of run.pausedBranches ?? []) {
    if (b.nodeId && !paused.has(b.nodeId)) paused.set(b.nodeId, b.reason ?? '')
  }
  if (run.pausedNode && !paused.has(run.pausedNode)) {
    paused.set(run.pausedNode, run.pauseReason ?? '')
  }
  const waiting = new Set(
    (run.arrivals ?? []).map((a) => a.nodeId ?? '').filter(Boolean),
  )
  for (const nodeId of [...paused.keys(), ...waiting]) entry(nodeId)

  // Pick each node's phase, most urgent first.
  const cancelled = run.state === FlowgraphRunState.CANCELLED
  for (const [nodeId, e] of out) {
    e.reason = paused.get(nodeId) ?? ''
    e.phase = paused.has(nodeId)
      ? 'paused'
      : e.running > 0
        ? cancelled
          ? 'cancelled'
          : 'running'
        : e.activations.length > 0
          ? 'done'
          : waiting.has(nodeId)
            ? cancelled
              ? 'cancelled'
              : 'waiting'
            : 'done'
  }
  return out
}

// NODE_PHASE_LABEL names a node's phase on its card and in the inspector.
const NODE_PHASE_LABEL: Record<NodeRunPhase, string> = {
  paused: 'Paused',
  running: 'Running',
  done: 'Done',
  waiting: 'Waiting',
  cancelled: 'Cancelled',
}

// nodePhaseText is a node's phase with its activation count, such as
// "Done ×3" or "Running 2 of 5".
export function nodePhaseText(n: NodeRun): string {
  const count = n.activations.length
  switch (n.phase) {
    case 'running':
      return count > 1 ? `Running ${n.running} of ${count}` : 'Running'
    case 'done':
      return count > 1 ? `Done ×${count}` : 'Done'
    default:
      return NODE_PHASE_LABEL[n.phase]
  }
}

// RunTone colors a run's or node's state glyph.
export type RunTone = 'live' | 'warn' | 'ok' | 'muted'

// RunStatus is a run's state as one label and tone. A running run holding
// paused branches reads as paused, since it needs its owner.
export interface RunStatus {
  label: string
  tone: RunTone
}

/** runStatus is a run summary's or run's state as the run list shows it. */
export function runStatus(run: {
  state?: FlowgraphRunState
  standing?: boolean
  pausedBranches?: number | unknown[]
}): RunStatus {
  const paused =
    typeof run.pausedBranches === 'number'
      ? run.pausedBranches
      : (run.pausedBranches?.length ?? 0)
  switch (run.state) {
    case FlowgraphRunState.RUNNING:
      if (paused > 0) return { label: `${paused} paused`, tone: 'warn' }
      return { label: run.standing ? 'Standing' : 'Running', tone: 'live' }
    case FlowgraphRunState.PAUSED:
      return { label: 'Paused', tone: 'warn' }
    case FlowgraphRunState.COMPLETE:
      return { label: 'Complete', tone: 'ok' }
    case FlowgraphRunState.CANCELLED:
      return { label: 'Cancelled', tone: 'muted' }
    default:
      return { label: 'Unknown', tone: 'muted' }
  }
}

// RunActions are the run controls the backend accepts for a run. They mirror
// CancelRun and ResumeRun in sdk/flowgraph/run/run.go, so the strip never
// offers a press the backend refuses.
export interface RunActions {
  cancel: boolean
  resume: boolean
  // move is set when a standing run executes another revision than the graph's
  // current one, so edits do not reach it until Resume moves it.
  move: boolean
}

/**
 * runActions returns the controls a run summary accepts, with revision the
 * graph's current one.
 */
export function runActions(
  run: FlowgraphRunSummary,
  revision: bigint,
): RunActions {
  const live =
    run.state === FlowgraphRunState.RUNNING ||
    run.state === FlowgraphRunState.PAUSED
  const resume =
    run.state === FlowgraphRunState.PAUSED ||
    (run.state === FlowgraphRunState.RUNNING && (run.pausedBranches ?? 0) > 0)
  const behind = (run.flowgraphRevision ?? 0n) !== revision
  return {
    cancel: live && !run.standing,
    resume,
    move: live && !resume && !!run.standing && behind,
  }
}

/**
 * summarizeRun is a run's list row read from its stored state, as
 * SummarizeRun in sdk/flowgraph/run-index.go builds it, so the strip shows
 * the watched run's newest state before the list catches up.
 */
export function summarizeRun(
  runKey: string,
  run: FlowgraphRun,
): FlowgraphRunSummary {
  const activations = run.activations ?? []
  return {
    runKey,
    state: run.state,
    standing: run.standing,
    flowgraphRevision: run.flowgraphRevision,
    startedAt: run.startedAt,
    settledAt: run.settledAt,
    activations: activations.length,
    running: activations.filter((a) => !a.done).length,
    pausedBranches: run.pausedBranches?.length ?? 0,
    pauseReason: run.pauseReason || run.pausedBranches?.[0]?.reason || '',
    parentRunKey: run.parentCallback?.parentRunKey ?? '',
  }
}

/** runName is a run key's last path segment, such as "doc-summary-3". */
export function runName(runKey: string): string {
  const i = runKey.lastIndexOf('/')
  return i >= 0 && i < runKey.length - 1 ? runKey.slice(i + 1) : runKey
}

/**
 * runTiming says when a run started and how long it took, such as "Started
 * Oct 6, 14:02, took 4.1 s". A run still going names only its start, since
 * the screen keeps no clock.
 */
export function runTiming(run: FlowgraphRunSummary): string {
  if (!run.startedAt) return 'Start time not recorded'
  const started = `Started ${formatWhen(run.startedAt)}`
  if (!run.settledAt) return started
  return `${started}, took ${formatDuration(run.settledAt.getTime() - run.startedAt.getTime())}`
}

/** runWhen is a run's start for a list row, or an empty string. */
export function runWhen(run: FlowgraphRunSummary): string {
  return run.startedAt ? formatWhen(run.startedAt) : ''
}

// formatWhen is a short local date and time, such as "Oct 6, 14:02".
function formatWhen(d: Date): string {
  return d.toLocaleString(undefined, {
    month: 'short',
    day: 'numeric',
    hour: '2-digit',
    minute: '2-digit',
  })
}

/** formatDuration is a span in milliseconds as "820 ms", "4.1 s", "48 s" or "3 min 2 s". */
function formatDuration(ms: number): string {
  if (ms < 0) ms = 0
  if (ms < 1000) return `${Math.round(ms)} ms`
  if (ms < 10_000) return `${(ms / 1000).toFixed(1)} s`
  if (ms < 60_000) return `${Math.round(ms / 1000)} s`
  const s = Math.round(ms / 1000)
  if (s < 3600) return `${Math.floor(s / 60)} min ${s % 60} s`
  return `${Math.floor(s / 3600)} h ${Math.floor((s % 3600) / 60)} min`
}

// RunPick is which run the canvas shows: the newest run, following new ones
// as they start; one run the person picked; or none.
export type RunPick =
  | { kind: 'latest' }
  | { kind: 'run'; runKey: string }
  | { kind: 'none' }

/** pickedRunKey resolves a pick against the newest-first run list. */
export function pickedRunKey(
  pick: RunPick,
  runs: FlowgraphRunSummary[] | undefined,
): string | null {
  switch (pick.kind) {
    case 'latest':
      return runs?.[0]?.runKey || null
    case 'run':
      return pick.runKey
    case 'none':
      return null
  }
}

/**
 * togglePick is the pick after a press on a run row: pressing the shown run
 * hides it, and pressing another shows that one.
 */
export function togglePick(
  pick: RunPick,
  runs: FlowgraphRunSummary[] | undefined,
  runKey: string,
): RunPick {
  if (pickedRunKey(pick, runs) === runKey) return { kind: 'none' }
  return runKey === runs?.[0]?.runKey
    ? { kind: 'latest' }
    : { kind: 'run', runKey }
}
