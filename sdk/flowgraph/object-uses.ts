import { iriToKey, keyToIRI } from '../world/graph-utils.js'
import type { IWorldState } from '../world/world-state.js'
import { Flowgraph } from './flowgraph.pb.js'
import { FlowgraphTypeID } from './flowgraph_typeid.pb.js'

// devicePlacementPredicate is sdk/flowgraph DevicePlacementPredicate: a
// Flowgraph runs the node its label names on the Device at the edge's end.
const devicePlacementPredicate = '<flowgraph/device>'

// flowgraphNodeCapabilityPrefix matches sdk/flowgraph NodeCapabilityID.
const flowgraphNodeCapabilityPrefix = 'flowgraph-node/'

// maxPlacementEdges bounds the placements read for one Device.
const maxPlacementEdges = 500

// ObjectUse is one authorized Flowgraph node that uses a World object.
export interface ObjectUse {
  flowgraphKey: string
  // flowgraphName is the graph's display name, or empty.
  flowgraphName: string
  nodeId: string
  // placed is set when the node runs on the object, and unset when the node is
  // bound to it.
  placed: boolean
  // deviceKeys lists all placed Device replica keys for this node in sorted order.
  deviceKeys: string[]
}

/**
 * parseNodeCapabilityId splits a Device capability ID created for a placed
 * Flowgraph node into its Flowgraph key and node ID, mirroring Go
 * ParseNodeCapabilityID. Returns null for any other capability ID.
 */
export function parseNodeCapabilityId(
  capabilityId: string,
): { flowgraphKey: string; nodeId: string } | null {
  if (!capabilityId.startsWith(flowgraphNodeCapabilityPrefix)) return null
  const rest = capabilityId.slice(flowgraphNodeCapabilityPrefix.length)
  const idx = rest.lastIndexOf('/')
  if (idx <= 0 || idx === rest.length - 1) return null
  return {
    flowgraphKey: rest.slice(0, idx),
    nodeId: rest.slice(idx + 1),
  }
}

/**
 * readObjectUses lists the nodes of every authorized Flowgraph in the World
 * that are bound to an object or placed on it, by graph and node, as
 * ReadObjectUses does in Go. Restricted or absent Flowgraphs are omitted
 * without leaking their matches or counts. It starts nothing.
 */
export async function readObjectUses(
  world: IWorldState,
  objectKey: string,
  signal?: AbortSignal,
): Promise<ObjectUse[]> {
  let graphKeys: string[]
  try {
    graphKeys = await world.listObjectsWithType(FlowgraphTypeID, signal)
  } catch (err) {
    if (isRestrictedError(err, signal)) return []
    throw err
  }
  if (graphKeys.length === 0) return []

  const [bodies, edges] = await Promise.all([
    world.getObjectBodies(graphKeys, signal).catch((err: unknown) => {
      if (isRestrictedError(err, signal)) return []
      throw err
    }),
    world
      .lookupGraphQuads(
        undefined,
        devicePlacementPredicate,
        keyToIRI(objectKey),
        undefined,
        maxPlacementEdges,
        signal,
      )
      .catch((err: unknown) => {
        if (isRestrictedError(err, signal)) return { quads: [] }
        throw err
      }),
  ])

  // Index authorized placement edges targeting objectKey.
  const placedOnTarget = new Set<string>()
  for (const edge of edges.quads ?? []) {
    if (!edge.subject || !edge.label) continue
    const nodeId = parsePlacementLabel(edge.label)
    if (!nodeId) continue
    placedOnTarget.add(`${iriToKey(edge.subject)}\n${nodeId}`)
  }

  // Only inspect graphs whose bodies the caller is authorized to read.
  const readableGraphs: Array<{ key: string; graph: Flowgraph }> = []
  for (const body of bodies) {
    if (!body.exists || !body.body || !body.objectKey) continue
    readableGraphs.push({
      key: body.objectKey,
      graph: Flowgraph.fromBinary(body.body),
    })
  }

  // Read all placement edges for authorized graphs that match objectKey so
  // multi-replica nodes report every placed Device copy cleanly.
  const matchedGraphs = new Set<string>()
  for (const { key, graph } of readableGraphs) {
    for (const nodeId of Object.keys(graph.nodes ?? {})) {
      const bound = graph.nodes?.[nodeId]?.objectKey === objectKey
      if (bound || placedOnTarget.has(`${key}\n${nodeId}`)) {
        matchedGraphs.add(key)
        break
      }
    }
  }
  const replicaDevices = new Map<string, Set<string>>()
  if (matchedGraphs.size > 0) {
    const graphEdgeLists = await Promise.all(
      [...matchedGraphs].map(async (graphKey) => {
        try {
          const res = await world.lookupGraphQuads(
            keyToIRI(graphKey),
            devicePlacementPredicate,
            undefined,
            undefined,
            maxPlacementEdges,
            signal,
          )
          return { graphKey, quads: res.quads ?? [] }
        } catch (err) {
          if (isRestrictedError(err, signal)) {
            return { graphKey, quads: [] }
          }
          throw err
        }
      }),
    )
    for (const { graphKey, quads } of graphEdgeLists) {
      for (const quad of quads) {
        if (!quad.obj || !quad.label) continue
        const nodeId = parsePlacementLabel(quad.label)
        if (!nodeId) continue
        const devKey = iriToKey(quad.obj)
        if (!devKey) continue
        const k = `${graphKey}\n${nodeId}`
        let set = replicaDevices.get(k)
        if (!set) {
          set = new Set<string>()
          replicaDevices.set(k, set)
        }
        set.add(devKey)
      }
    }
  }

  // Match each node's binding or placement across authorized graphs only.
  const uses: ObjectUse[] = []
  for (const { key: flowgraphKey, graph } of readableGraphs) {
    for (const nodeId of Object.keys(graph.nodes ?? {}).toSorted()) {
      const bound = graph.nodes?.[nodeId]?.objectKey === objectKey
      const placed = placedOnTarget.has(`${flowgraphKey}\n${nodeId}`)
      if (!bound && !placed) continue
      const devices = [
        ...(replicaDevices.get(`${flowgraphKey}\n${nodeId}`) ?? []),
      ].toSorted()
      uses.push({
        flowgraphKey,
        flowgraphName: graph.name ?? '',
        nodeId,
        placed: !bound,
        deviceKeys: devices,
      })
    }
  }
  return uses.toSorted(
    (a, b) =>
      a.flowgraphKey.localeCompare(b.flowgraphKey) ||
      a.nodeId.localeCompare(b.nodeId),
  )
}

/**
 * readObjectUseFromCapabilityId resolves a Device capability ID created for a
 * placed Flowgraph node into an authorized ObjectUse, returning null when the
 * capability does not belong to a Flowgraph or the graph is restricted/missing.
 */
export async function readObjectUseFromCapabilityId(
  world: IWorldState,
  capabilityId: string,
  signal?: AbortSignal,
): Promise<ObjectUse | null> {
  const parsed = parseNodeCapabilityId(capabilityId)
  if (!parsed) return null
  try {
    const bodies = await world.getObjectBodies([parsed.flowgraphKey], signal)
    const body = bodies[0]
    if (!body?.exists || !body.body) return null
    const graph = Flowgraph.fromBinary(body.body)
    if (!graph.nodes?.[parsed.nodeId]) return null
    const edges = await world.lookupGraphQuads(
      keyToIRI(parsed.flowgraphKey),
      devicePlacementPredicate,
      undefined,
      undefined,
      maxPlacementEdges,
      signal,
    )
    const deviceKeys = new Set<string>()
    for (const quad of edges.quads ?? []) {
      if (!quad.obj || !quad.label) continue
      if (parsePlacementLabel(quad.label) !== parsed.nodeId) continue
      const devKey = iriToKey(quad.obj)
      if (devKey) deviceKeys.add(devKey)
    }
    return {
      flowgraphKey: parsed.flowgraphKey,
      flowgraphName: graph.name ?? '',
      nodeId: parsed.nodeId,
      placed: true,
      deviceKeys: [...deviceKeys].toSorted(),
    }
  } catch (err) {
    if (isRestrictedError(err, signal)) return null
    throw err
  }
}

function parsePlacementLabel(label: string): string | null {
  try {
    const parsed: unknown = JSON.parse(label)
    return typeof parsed === 'string' && parsed ? parsed : null
  } catch {
    return null
  }
}

function isRestrictedError(err: unknown, signal?: AbortSignal): boolean {
  if (signal?.aborted) return false
  const msg =
    err instanceof Error ? err.message.toLowerCase() : String(err).toLowerCase()
  return (
    msg.includes('permission denied') ||
    msg.includes('forbidden') ||
    msg.includes('unauthorized') ||
    msg.includes('access denied') ||
    msg.includes('not found')
  )
}
