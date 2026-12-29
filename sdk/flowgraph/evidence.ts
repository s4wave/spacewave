import {
  FlowgraphPlacementKind,
  type FlowgraphRun,
  type FlowgraphSnapshot,
} from './flowgraph.pb.js'

/** ExecutionKind distinguishes a standing live service from a completed attempt. */
export type ExecutionKind = 'standing-service' | 'completed-attempt'

/** EvidenceGapCode classifies one explicit gap when reopening pinned evidence. */
export type EvidenceGapCode =
  | 'host-offline'
  | 'host-missing'
  | 'host-unknown'
  | 'time-unknown'
  | 'revision-unknown'
  | 'live-logs-unavailable'
  | 'task-missing'

/** EvidenceGap names one missing piece of evidence when reopening a pinned result. */
export interface EvidenceGap {
  code: EvidenceGapCode
  detail: string
}

/** PinnedResultEvidence captures immutable historical host, time, and revision facts. */
export interface PinnedResultEvidence {
  flowgraphKey: string
  runKey?: string
  nodeId: string
  taskKey?: string
  kind: ExecutionKind
  attempt?: number
  flowgraphRevision?: bigint
  preparedRevisionId?: string
  hostDeviceKey?: string
  hostLabel?: string
  startedAt?: Date
  settledAt?: Date
  outputPort?: string
}

/** ReopenedEvidence combines preserved pinned facts with current live placement and gaps. */
export interface ReopenedEvidence {
  pinned: PinnedResultEvidence
  currentHostDeviceKeys: string[]
  serviceMoved: boolean
  hostReachable: boolean
  liveLogsAvailable: boolean
  gaps: EvidenceGap[]
}

/** classifyRunExecution distinguishes standing services from completed attempts. */
export function classifyRunExecution(run: FlowgraphRun): ExecutionKind {
  return run.standing ? 'standing-service' : 'completed-attempt'
}

/** pinRunEvidence pins one node or task from a FlowgraphRun with immutable placement facts. */
export function pinRunEvidence(
  runKey: string,
  run: FlowgraphRun,
  nodeId: string,
  taskKey?: string,
  hostLabels?: ReadonlyMap<string, string>,
): PinnedResultEvidence {
  const activations = run.activations ?? []
  const matched = taskKey
    ? activations.find((a) => a.taskKey === taskKey)
    : [...activations].reverse().find((a) => a.nodeId === nodeId)
  const resolvedNode = nodeId || matched?.nodeId || ''
  const hostDeviceKey = firstPlacedDevice(run.placements?.[resolvedNode])
  const kind: ExecutionKind = matched?.done
    ? 'completed-attempt'
    : classifyRunExecution(run)
  const rev =
    matched?.flowgraphRevision && matched.flowgraphRevision > 0n
      ? matched.flowgraphRevision
      : run.flowgraphRevision
  return {
    flowgraphKey: run.flowgraphKey ?? '',
    runKey,
    nodeId: resolvedNode,
    taskKey: taskKey || matched?.taskKey || undefined,
    kind,
    attempt: matched?.attempt || undefined,
    flowgraphRevision: rev && rev > 0n ? rev : undefined,
    preparedRevisionId:
      matched?.preparedRevisionId ||
      run.selectedPreparedRevisionId ||
      undefined,
    hostDeviceKey: hostDeviceKey || undefined,
    hostLabel: hostDeviceKey ? hostLabels?.get(hostDeviceKey) : undefined,
    startedAt: matched?.capture?.capturedAt ?? run.startedAt,
    settledAt: run.settledAt,
    outputPort: matched?.output || undefined,
  }
}

/** pinStandingNodeEvidence pins a standing node's host, time, and revision snapshot. */
export function pinStandingNodeEvidence(
  flowgraphKey: string,
  snapshot: FlowgraphSnapshot,
  nodeId: string,
  observedAt?: Date,
  hostLabels?: ReadonlyMap<string, string>,
): PinnedResultEvidence {
  const hostDeviceKey = firstPlacedDevice(snapshot.placements?.[nodeId])
  return {
    flowgraphKey,
    nodeId,
    kind: 'standing-service',
    flowgraphRevision:
      snapshot.revision && snapshot.revision > 0n
        ? snapshot.revision
        : undefined,
    hostDeviceKey: hostDeviceKey || undefined,
    hostLabel: hostDeviceKey ? hostLabels?.get(hostDeviceKey) : undefined,
    startedAt: observedAt,
  }
}

/**
 * reopenPinnedEvidence compares preserved pinned evidence against the latest
 * snapshot and host reachability without mutating the old host, time, or revision.
 */
export function reopenPinnedEvidence(
  pinned: PinnedResultEvidence,
  currentSnapshot: FlowgraphSnapshot | null,
  options?: {
    hostExists?: (deviceKey: string) => boolean
    hostOnline?: (deviceKey: string) => boolean
    taskExists?: (taskKey: string) => boolean
  },
): ReopenedEvidence {
  const currentHostDeviceKeys = currentSnapshot
    ? placedDevicesOf(currentSnapshot.placements?.[pinned.nodeId])
    : []
  const serviceMoved =
    Boolean(pinned.hostDeviceKey) &&
    currentHostDeviceKeys.length > 0 &&
    !currentHostDeviceKeys.includes(pinned.hostDeviceKey!)

  const gaps: EvidenceGap[] = []
  if (!pinned.flowgraphRevision || pinned.flowgraphRevision <= 0n) {
    gaps.push({
      code: 'revision-unknown',
      detail: 'Flowgraph revision was not recorded when this result was pinned',
    })
  }
  if (!pinned.startedAt && !pinned.settledAt) {
    gaps.push({
      code: 'time-unknown',
      detail:
        'observation or start time was not recorded when this result was pinned',
    })
  }

  let hostReachable = false
  let liveLogsAvailable = false
  if (!pinned.hostDeviceKey) {
    gaps.push({
      code: 'host-unknown',
      detail: 'original host Device was not recorded for this result',
    })
    gaps.push({
      code: 'live-logs-unavailable',
      detail: 'live logs are unavailable because no host Device was recorded',
    })
  } else if (options?.hostExists && !options.hostExists(pinned.hostDeviceKey)) {
    gaps.push({
      code: 'host-missing',
      detail: `recorded host Device ${pinned.hostDeviceKey} is no longer present in the Space`,
    })
    gaps.push({
      code: 'live-logs-unavailable',
      detail: `live logs are unavailable because recorded host ${pinned.hostDeviceKey} is absent`,
    })
  } else if (options?.hostOnline && !options.hostOnline(pinned.hostDeviceKey)) {
    gaps.push({
      code: 'host-offline',
      detail: `recorded host Device ${pinned.hostDeviceKey} is offline or disconnected`,
    })
    gaps.push({
      code: 'live-logs-unavailable',
      detail: `live logs are unavailable while recorded host ${pinned.hostDeviceKey} is offline`,
    })
  } else {
    hostReachable = true
    if (serviceMoved) {
      gaps.push({
        code: 'live-logs-unavailable',
        detail: `live service moved away from recorded host ${pinned.hostDeviceKey}; pinned host no longer runs this copy`,
      })
    } else {
      liveLogsAvailable = true
    }
  }

  if (
    pinned.taskKey &&
    options?.taskExists &&
    !options.taskExists(pinned.taskKey)
  ) {
    gaps.push({
      code: 'task-missing',
      detail: `recorded Task ${pinned.taskKey} is no longer stored in the Space`,
    })
  }

  return {
    pinned,
    currentHostDeviceKeys,
    serviceMoved,
    hostReachable,
    liveLogsAvailable,
    gaps,
  }
}

function placedDevicesOf(
  placements:
    | { copies?: Array<{ kind?: FlowgraphPlacementKind; objectKey?: string }> }
    | undefined,
): string[] {
  const seen = new Set<string>()
  for (const cp of placements?.copies ?? []) {
    if (cp.kind === FlowgraphPlacementKind.DEVICE && cp.objectKey) {
      seen.add(cp.objectKey)
    }
  }
  return [...seen].toSorted()
}

function firstPlacedDevice(
  placements:
    | { copies?: Array<{ kind?: FlowgraphPlacementKind; objectKey?: string }> }
    | undefined,
): string {
  return placedDevicesOf(placements)[0] ?? ''
}
