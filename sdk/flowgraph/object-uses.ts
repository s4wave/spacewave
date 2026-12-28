import { iriToKey, keyToIRI } from '../world/graph-utils.js'
import type { IWorldState } from '../world/world-state.js'
import { Flowgraph } from './flowgraph.pb.js'
import { FlowgraphTypeID } from './flowgraph_typeid.pb.js'

// devicePlacementPredicate is sdk/flowgraph DevicePlacementPredicate: a
// Flowgraph runs the node its label names on the Device at the edge's end.
const devicePlacementPredicate = '<flowgraph/device>'

// maxPlacementEdges bounds the placements read for one Device.
const maxPlacementEdges = 500

// ObjectUse is one Flowgraph node that uses a World object.
export interface ObjectUse {
  flowgraphKey: string
  // flowgraphName is the graph's display name, or empty.
  flowgraphName: string
  nodeId: string
  // placed is set when the node runs on the object, and unset when the node is
  // bound to it.
  placed: boolean
}

/**
 * readObjectUses lists the nodes of every Flowgraph in the World that are bound
 * to an object or placed on it, by graph and node, as ReadObjectUses does in
 * Go. A binding has no graph edge, so it reads each graph's body once. It
 * starts nothing.
 */
export async function readObjectUses(
  world: IWorldState,
  objectKey: string,
  signal?: AbortSignal,
): Promise<ObjectUse[]> {
  const graphKeys = await world.listObjectsWithType(FlowgraphTypeID, signal)
  if (graphKeys.length === 0) return []
  const [bodies, edges] = await Promise.all([
    world.getObjectBodies(graphKeys, signal),
    world.lookupGraphQuads(
      undefined,
      devicePlacementPredicate,
      keyToIRI(objectKey),
      undefined,
      maxPlacementEdges,
      signal,
    ),
  ])

  // Index the nodes placed on the object by graph.
  const placed = new Set<string>()
  for (const edge of edges.quads ?? []) {
    if (!edge.subject || !edge.label) continue
    let nodeId: unknown
    try {
      nodeId = JSON.parse(edge.label)
    } catch {
      continue
    }
    if (typeof nodeId !== 'string' || !nodeId) continue
    placed.add(`${iriToKey(edge.subject)}\n${nodeId}`)
  }

  // Match each node's binding or placement.
  const uses: ObjectUse[] = []
  for (const body of bodies) {
    if (!body.exists || !body.body || !body.objectKey) continue
    const flowgraphKey = body.objectKey
    const graph = Flowgraph.fromBinary(body.body)
    for (const nodeId of Object.keys(graph.nodes ?? {}).toSorted()) {
      const bound = graph.nodes?.[nodeId]?.objectKey === objectKey
      if (!bound && !placed.has(`${flowgraphKey}\n${nodeId}`)) continue
      uses.push({
        flowgraphKey,
        flowgraphName: graph.name ?? '',
        nodeId,
        placed: !bound,
      })
    }
  }
  return uses.toSorted((a, b) => a.flowgraphKey.localeCompare(b.flowgraphKey))
}
