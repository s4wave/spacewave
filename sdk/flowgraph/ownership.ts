import { keyToIRI } from '../world/graph-utils.js'
import type { IWorldState } from '../world/world-state.js'
import {
  FlowgraphBindingState,
  type FlowgraphBinding,
  type FlowgraphNode,
  type FlowgraphSnapshot,
} from './flowgraph.pb.js'

export const PARAM_OWNER = 'flowgraph.owner'
export const PARAM_MANAGED_BY = 'flowgraph.managed-by'
export const PARAM_OWNER_KEY = 'flowgraph.owner-key'
export const PARAM_OWNER_UID = 'flowgraph.owner-uid'
export const OWNER_USER = 'user'
export const BROKEN_CONNECTION_PREDICATE = '<flowgraph/broken-connection>'

/** NodeOwnership describes who owns a Flowgraph node and which surface edits it. */
export interface NodeOwnership {
  nodeId: string
  owner: string
  managed: boolean
  managedBy?: string
  ownerObjectKey?: string
  ownerUid?: string
  editableVia: string
}

/** BrokenConnectionRecord captures an orphaned user connection after a managed node change. */
export interface BrokenConnectionRecord {
  connectionId: string
  outputNode: string
  outputPort: string
  inputNode: string
  inputPort: string
  reason: string
  previousOwner?: string
}

/** ConnectionInspection reports ownership, monitor attachment, survival, and repair needs. */
export interface ConnectionInspection {
  connectionId: string
  outputNode: string
  outputPort: string
  inputNode: string
  inputPort: string
  owner: string
  sourceOwner: NodeOwnership
  targetOwner: NodeOwnership
  isMonitor: boolean
  survives: boolean
  needsRepair: boolean
  repairReason?: string
  broken: boolean
}

/** classifyNodeOwnership classifies a Flowgraph node as user-authored or controller-managed. */
export function classifyNodeOwnership(
  nodeId: string,
  node: FlowgraphNode | undefined,
): NodeOwnership {
  const params = node?.parameters ?? {}
  const owner = lookupOwnershipParam(params, PARAM_OWNER, '.owner')
  const managedBy = lookupOwnershipParam(
    params,
    PARAM_MANAGED_BY,
    '.managed-by',
  )
  const ownerKey = lookupOwnershipParam(params, PARAM_OWNER_KEY, '.owner-key')
  const ownerUid = lookupOwnershipParam(params, PARAM_OWNER_UID, '.owner-uid')

  if (owner && owner !== OWNER_USER) {
    const managed = managedBy || node?.typeId || owner
    return {
      nodeId,
      owner,
      managed: true,
      managedBy: managed,
      ownerObjectKey: ownerKey || node?.objectKey || undefined,
      ownerUid: ownerUid || undefined,
      editableVia: managed,
    }
  }
  return {
    nodeId,
    owner: OWNER_USER,
    managed: false,
    editableVia: 'flowgraph',
  }
}

function lookupOwnershipParam(
  params: Record<string, string>,
  exact: string,
  suffix: string,
): string {
  if (params[exact]) return params[exact]
  for (const key of Object.keys(params).toSorted()) {
    if (key.endsWith(suffix) && params[key]) return params[key]!
  }
  return ''
}

/** readBrokenConnections loads recorded broken-connection quads for graphKey. */
export async function readBrokenConnections(
  world: IWorldState,
  graphKey: string,
  signal?: AbortSignal,
): Promise<BrokenConnectionRecord[]> {
  const res = await world.lookupGraphQuads(
    keyToIRI(graphKey),
    BROKEN_CONNECTION_PREDICATE,
    undefined,
    undefined,
    500,
    signal,
  )
  const records: BrokenConnectionRecord[] = []
  for (const quad of res.quads ?? []) {
    const pred = quad.predicate ?? ''
    if (
      pred &&
      pred !== BROKEN_CONNECTION_PREDICATE &&
      !pred.endsWith('/broken-connection>')
    ) {
      continue
    }
    if (!quad.label) continue
    const parsed = decodeBrokenConnectionLabel(quad.label)
    if (parsed) records.push(parsed)
  }
  return records.toSorted((a, b) =>
    a.connectionId.localeCompare(b.connectionId),
  )
}

/**
 * inspectFlowgraphConnections inspects live and broken connections on a snapshot,
 * identifying who owns each change, which monitors survived a refresh, and
 * which connections need explicit repair after replacement.
 */
export function inspectFlowgraphConnections(
  snapshot: FlowgraphSnapshot,
  brokenRecords: readonly BrokenConnectionRecord[] = [],
): ConnectionInspection[] {
  const nodes = snapshot.state?.nodes ?? {}
  const connections = snapshot.state?.connections ?? {}
  const bindings = snapshot.bindings ?? {}
  const results: ConnectionInspection[] = []

  for (const id of Object.keys(connections).toSorted()) {
    const conn = connections[id]!
    const outNodeId = conn.outputNode ?? ''
    const outPort = conn.outputPort ?? ''
    const inNodeId = conn.inputNode ?? ''
    const inPort = conn.inputPort ?? ''
    const srcNode = nodes[outNodeId]
    const dstNode = nodes[inNodeId]
    const srcOwner = classifyNodeOwnership(outNodeId, srcNode)
    const dstOwner = classifyNodeOwnership(inNodeId, dstNode)
    const isMonitor = srcOwner.managed && !dstOwner.managed

    let needsRepair = false
    let repairReason: string | undefined
    if (!srcNode) {
      needsRepair = true
      repairReason = `source node ${outNodeId} was removed`
    } else if (!dstNode) {
      needsRepair = true
      repairReason = `target node ${inNodeId} was removed`
    } else if (!hasEffectivePort(srcNode, bindings[outNodeId], outPort)) {
      needsRepair = true
      repairReason = `source port ${outNodeId}.${outPort} is no longer declared`
    } else if (!hasEffectivePort(dstNode, bindings[inNodeId], inPort)) {
      needsRepair = true
      repairReason = `target port ${inNodeId}.${inPort} is no longer declared`
    }

    results.push({
      connectionId: id,
      outputNode: outNodeId,
      outputPort: outPort,
      inputNode: inNodeId,
      inputPort: inPort,
      owner: OWNER_USER,
      sourceOwner: srcOwner,
      targetOwner: dstOwner,
      isMonitor,
      survives: !needsRepair,
      needsRepair,
      repairReason,
      broken: false,
    })
  }

  for (const rec of brokenRecords) {
    const dstOwner = classifyNodeOwnership(rec.inputNode, nodes[rec.inputNode])
    const prevOwner = rec.previousOwner || 'controller'
    results.push({
      connectionId: rec.connectionId,
      outputNode: rec.outputNode,
      outputPort: rec.outputPort,
      inputNode: rec.inputNode,
      inputPort: rec.inputPort,
      owner: OWNER_USER,
      sourceOwner: {
        nodeId: rec.outputNode,
        owner: prevOwner,
        managed: true,
        editableVia: prevOwner,
      },
      targetOwner: dstOwner,
      isMonitor: !dstOwner.managed,
      survives: false,
      needsRepair: true,
      repairReason:
        rec.reason ||
        `source node ${rec.outputNode} was replaced; repair required`,
      broken: true,
    })
  }
  return results
}

function hasEffectivePort(
  node: FlowgraphNode,
  binding: FlowgraphBinding | undefined,
  portName: string,
): boolean {
  if ((node.ports ?? []).some((p) => p.name === portName)) return true
  if (binding?.state === FlowgraphBindingState.BOUND) {
    return (binding.ports ?? []).some((p) => p.name === portName)
  }
  return false
}

function decodeBrokenConnectionLabel(
  label: string,
): BrokenConnectionRecord | null {
  try {
    const unquoted: unknown = JSON.parse(label)
    if (typeof unquoted === 'string') {
      const parts = unquoted.split('&')
      if (parts.length === 7) {
        const fields = parts.map((p) =>
          decodeURIComponent(p.replace(/\+/g, ' ')),
        )
        if (fields[0] && fields[3]) {
          return {
            connectionId: fields[0],
            outputNode: fields[1] ?? '',
            outputPort: fields[2] ?? '',
            inputNode: fields[3],
            inputPort: fields[4] ?? '',
            reason: fields[5] ?? '',
            previousOwner: fields[6] || undefined,
          }
        }
      }
      const asObj = JSON.parse(unquoted) as Partial<BrokenConnectionRecord>
      if (asObj.connectionId && asObj.inputNode) {
        return {
          connectionId: asObj.connectionId,
          outputNode: asObj.outputNode ?? '',
          outputPort: asObj.outputPort ?? '',
          inputNode: asObj.inputNode,
          inputPort: asObj.inputPort ?? '',
          reason: asObj.reason ?? '',
          previousOwner: asObj.previousOwner,
        }
      }
    }
  } catch {
    return null
  }
  return null
}
