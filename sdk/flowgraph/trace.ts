import { DeviceCapabilityState } from '../device/device.pb.js'
import {
  FlowgraphBindingState,
  FlowgraphPlacementKind,
  type FlowgraphBinding,
  type FlowgraphNode,
  type FlowgraphPlacementStatus,
  type FlowgraphSnapshot,
} from './flowgraph.pb.js'
import { classifyNodeOwnership, type NodeOwnership } from './ownership.js'

/** ActionDecision mirrors Go ActionDecision with 403/503 refusal parity. */
export interface ActionDecision {
  action: string
  allowed: boolean
  deniedCode?: number
  deniedReason?: string
}

/** MissingLink identifies the first unmet link in a node's readiness chain at its source. */
export interface MissingLink {
  stage: string
  source: string
  detail: string
}

/** TraceCopy describes one placed Device copy of a traced node. */
export interface TraceCopy {
  deviceKey: string
  state: string
  detail?: string
  online: boolean
}

/** FlowgraphNodeTrace is the canonical trace shape shared by CLI, TUI, web, and SDK. */
export interface FlowgraphNodeTrace {
  objectKey?: string
  flowgraphKey: string
  flowgraphName?: string
  nodeId: string
  nodeType: string
  revision: bigint
  state: string
  ownership: NodeOwnership
  unmetRequirements: string[]
  copies: TraceCopy[]
  evidence: string[]
  firstMissingLink?: MissingLink
  actions: ActionDecision[]
}

/** TraceOptions configures caller permissions and live Device reachability. */
export interface TraceOptions {
  canEdit?: boolean
  canReadLogs?: boolean
  deviceOnline?: (deviceKey: string) => boolean
}

/**
 * traceFlowgraphNode derives the canonical FlowgraphNodeTrace from a snapshot,
 * matching Go TraceFlowgraphNode field-for-field across CLI, TUI, web, and SDK.
 */
export function traceFlowgraphNode(
  graphKey: string,
  snapshot: FlowgraphSnapshot,
  nodeId: string,
  opts: TraceOptions = {},
): FlowgraphNodeTrace | null {
  const state = snapshot.state
  const node = state?.nodes?.[nodeId]
  if (!node) return null

  const ownership = classifyNodeOwnership(nodeId, node)
  const binding = snapshot.bindings?.[nodeId]
  const draft = snapshot.drafts?.[nodeId] ?? ''
  const pstatus = snapshot.placementStatuses?.[nodeId]
  const placements = snapshot.placements?.[nodeId]
  const revision = snapshot.revision ?? 0n

  const evidence: string[] = [
    `flowgraph ${graphKey} rev ${revision.toString()}`,
  ]
  if (binding) {
    evidence.push(
      `binding ${binding.objectKey ?? ''} (${bindingStateLabel(binding.state)})`,
    )
  }

  const copyStatusByDevice = new Map(
    (pstatus?.copies ?? []).map((c) => [c.deviceKey ?? '', c]),
  )
  const copies: TraceCopy[] = []
  let anyActive = false
  let anyOnline = false
  for (const cp of placements?.copies ?? []) {
    if (cp.kind !== FlowgraphPlacementKind.DEVICE || !cp.objectKey) continue
    const devKey = cp.objectKey
    const found = copyStatusByDevice.get(devKey)
    const capState = found?.state ?? DeviceCapabilityState.UNKNOWN
    const detail = found?.detail ?? ''
    const online = opts.deviceOnline
      ? opts.deviceOnline(devKey)
      : capState === DeviceCapabilityState.ACTIVE
    if (capState === DeviceCapabilityState.ACTIVE) anyActive = true
    if (online) anyOnline = true
    const stateName = formatCopyStateName(capState)
    copies.push({
      deviceKey: devKey,
      state: stateName,
      detail: detail || undefined,
      online,
    })
    evidence.push(`placement ${devKey} (${stateName})`)
  }

  const unmetRequirements: string[] = []
  if (pstatus?.waiting) {
    unmetRequirements.push(pstatus.waiting)
    evidence.push(`waiting: ${pstatus.waiting}`)
  }

  const { firstMissingLink, readiness } = classifyFirstMissingLink(
    node,
    binding,
    draft,
    pstatus,
    copies,
    anyActive,
    anyOnline,
  )
  const actions = buildTraceActions(
    ownership,
    copies,
    anyActive,
    anyOnline,
    opts,
  )

  return {
    objectKey: node.objectKey || undefined,
    flowgraphKey: graphKey,
    flowgraphName: state?.name || undefined,
    nodeId,
    nodeType: node.typeId ?? '',
    revision,
    state: readiness,
    ownership,
    unmetRequirements,
    copies,
    evidence,
    firstMissingLink,
    actions,
  }
}

function classifyFirstMissingLink(
  node: FlowgraphNode,
  binding: FlowgraphBinding | undefined,
  draft: string,
  pstatus: FlowgraphPlacementStatus | undefined,
  copies: TraceCopy[],
  anyActive: boolean,
  anyOnline: boolean,
): { firstMissingLink?: MissingLink; readiness: string } {
  if (draft) {
    return {
      firstMissingLink: {
        stage: 'node-type',
        source: `plugin-registry:${node.typeId ?? ''}`,
        detail: draft,
      },
      readiness: 'draft',
    }
  }
  if (binding) {
    if (binding.state === FlowgraphBindingState.UNAVAILABLE) {
      return {
        firstMissingLink: {
          stage: 'binding',
          source: `world:${binding.objectKey ?? ''}`,
          detail: `bound object ${binding.objectKey ?? ''} is not present in the Space`,
        },
        readiness: 'unbound',
      }
    }
    if (binding.state === FlowgraphBindingState.UNREGISTERED) {
      return {
        firstMissingLink: {
          stage: 'object-type',
          source: `objecttype-registry:${binding.typeId ?? ''}`,
          detail: binding.detail ?? '',
        },
        readiness: 'unbound',
      }
    }
  }
  if (pstatus?.waiting) {
    return {
      firstMissingLink: classifyWaitingMissingLink(node, pstatus.waiting),
      readiness: 'waiting',
    }
  }
  const hasStep = node.step_presence?.case === 'step'
  if (copies.length === 0 && !hasStep) {
    return {
      firstMissingLink: {
        stage: 'placement',
        source: 'scheduler',
        detail: 'node is not placed on any Device',
      },
      readiness: 'waiting',
    }
  }
  for (const cp of copies) {
    if (cp.state === 'rejected') {
      return {
        firstMissingLink: {
          stage: 'policy',
          source: cp.deviceKey,
          detail: cp.detail ?? '',
        },
        readiness: 'degraded',
      }
    }
    if (!cp.online && !anyOnline) {
      return {
        firstMissingLink: {
          stage: 'transport',
          source: cp.deviceKey,
          detail: `placed Device ${cp.deviceKey} is offline`,
        },
        readiness: 'offline',
      }
    }
  }
  if (copies.length > 0 && !anyActive) {
    const first = copies[0]!
    return {
      firstMissingLink: {
        stage: 'device',
        source: first.deviceKey,
        detail: first.detail ?? '',
      },
      readiness: 'waiting',
    }
  }
  return { readiness: 'running' }
}

function classifyWaitingMissingLink(
  node: FlowgraphNode,
  waiting: string,
): MissingLink {
  const lower = waiting.toLowerCase()
  if (lower.includes('device policy')) {
    return {
      stage: 'policy',
      source: `device-policy:${node.typeId ?? ''}`,
      detail: waiting,
    }
  }
  if (lower.includes('no running forge worker')) {
    return { stage: 'worker', source: 'forge-worker', detail: waiting }
  }
  if (lower.includes('cannot take it')) {
    return { stage: 'worker', source: 'forge-capacity', detail: waiting }
  }
  if (lower.includes('no device') || lower.includes('no free device')) {
    return { stage: 'device', source: 'space-devices', detail: waiting }
  }
  return { stage: 'placement', source: 'scheduler', detail: waiting }
}

function buildTraceActions(
  ownership: NodeOwnership,
  copies: TraceCopy[],
  anyActive: boolean,
  anyOnline: boolean,
  opts: TraceOptions,
): ActionDecision[] {
  const actions: ActionDecision[] = [{ action: 'inspect', allowed: true }]

  if (!opts.canEdit) {
    actions.push({
      action: 'edit',
      allowed: false,
      deniedCode: 403,
      deniedReason: 'caller lacks write permission on this Flowgraph',
    })
  } else if (ownership.managed) {
    actions.push({
      action: 'edit',
      allowed: false,
      deniedCode: 403,
      deniedReason: `managed by ${ownership.owner}; route changes through ${ownership.editableVia}`,
    })
  } else {
    actions.push({ action: 'edit', allowed: true })
  }

  for (const actionName of ['open-port', 'read-logs']) {
    if (!opts.canReadLogs) {
      actions.push({
        action: actionName,
        allowed: false,
        deniedCode: 403,
        deniedReason: 'caller is not authorized to access node streams or logs',
      })
    } else if (copies.length === 0) {
      actions.push({
        action: actionName,
        allowed: false,
        deniedCode: 503,
        deniedReason: 'node is not placed on any Device',
      })
    } else if (!anyOnline) {
      actions.push({
        action: actionName,
        allowed: false,
        deniedCode: 503,
        deniedReason: 'placed Device is offline',
      })
    } else if (!anyActive) {
      actions.push({
        action: actionName,
        allowed: false,
        deniedCode: 503,
        deniedReason: 'node is not active on its placed Device',
      })
    } else {
      actions.push({ action: actionName, allowed: true })
    }
  }
  return actions
}

function formatCopyStateName(state: DeviceCapabilityState): string {
  switch (state) {
    case DeviceCapabilityState.ACTIVE:
      return 'active'
    case DeviceCapabilityState.AVAILABLE:
      return 'available'
    case DeviceCapabilityState.DECLARED:
      return 'declared'
    case DeviceCapabilityState.DISABLED:
      return 'disabled'
    case DeviceCapabilityState.GRANT_BLOCKED:
      return 'grant-blocked'
    case DeviceCapabilityState.REJECTED:
      return 'rejected'
    default:
      return 'unknown'
  }
}

function bindingStateLabel(state: FlowgraphBindingState | undefined): string {
  switch (state) {
    case FlowgraphBindingState.BOUND:
      return 'FLOWGRAPH_BINDING_STATE_BOUND'
    case FlowgraphBindingState.UNREGISTERED:
      return 'FLOWGRAPH_BINDING_STATE_UNREGISTERED'
    case FlowgraphBindingState.UNAVAILABLE:
      return 'FLOWGRAPH_BINDING_STATE_UNAVAILABLE'
    case FlowgraphBindingState.UNBOUND:
      return 'FLOWGRAPH_BINDING_STATE_UNBOUND'
    default:
      return 'FLOWGRAPH_BINDING_STATE_UNKNOWN'
  }
}
