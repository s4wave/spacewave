import { Vector3 } from 'three'

import { DeviceTypeID } from '@s4wave/sdk/device/device_typeid.pb.js'
import { Flowgraph } from '@s4wave/sdk/flowgraph/flowgraph.pb.js'
import type { Scene } from '@s4wave/sdk/scene/scene.pb.js'
import { changePattern } from '@s4wave/sdk/world/change-feed.js'
import type {
  KeyedSetReader,
  KeyedSetSource,
} from '@s4wave/sdk/world/entity-set.js'
import { iriToKey, isIRI, keyToIRI } from '@s4wave/sdk/world/graph-utils.js'
import { TypePred, typeIDFromIRI } from '@s4wave/sdk/world/types/types.js'
import { GraphEdgeBucketDirection } from '@s4wave/sdk/world/world.pb.js'

import type { Point } from './graph-layout.js'
import type { FrameMarker } from './marker-layer.js'

// FLOWGRAPH_LAYER_ID is the default id when the viewer puts a Flowgraph layer.
export const FLOWGRAPH_LAYER_ID = 'flowgraph'

// Placement predicates mirror sdk/flowgraph/placements.go.
export const DEVICE_PLACEMENT_PRED = '<flowgraph/device>'
export const ACTOR_PLACEMENT_PRED = '<flowgraph/actor>'
export const ACTOR_TEMPLATE_PLACEMENT_PRED = '<flowgraph/actor-template>'

// FlowgraphHostKind classifies which placement edge links a Flowgraph node to
// its host object.
export type FlowgraphHostKind = 'device' | 'actor' | 'actor-template'

// FlowgraphHostPlacement is one host assignment for a Flowgraph node.
export interface FlowgraphHostPlacement {
  readonly kind: FlowgraphHostKind
  readonly objectKey: string
}

// FlowgraphOverlayData is one watched Flowgraph with its placement edges and
// resolved host object types.
export interface FlowgraphOverlayData {
  readonly flowgraphKey: string
  readonly flowgraph: Flowgraph
  readonly placements: ReadonlyMap<string, readonly FlowgraphHostPlacement[]>
  readonly hostTypes: ReadonlyMap<string, string>
}

// HostPosition is a host object's resolved position in the Scene's root frame.
export interface HostPosition {
  readonly frameKey: string
  readonly position: Point
  readonly objectType: string
}

// PlacedFlowgraphNode is a Flowgraph node whose host has a known position in
// the Scene.
export interface PlacedFlowgraphNode {
  readonly id: string
  readonly nodeId: string
  readonly typeId: string
  readonly hostKey: string
  readonly hostType: string
  readonly hostFrameKey: string
  readonly position: Point
}

// UnplacedFlowgraphNode is a Flowgraph node with no known position in the
// Scene, listed in the overlay panel instead of placed in 3D.
export interface UnplacedFlowgraphNode {
  readonly id: string
  readonly nodeId: string
  readonly typeId: string
  readonly hostKey: string | null
  readonly hostType: string
  readonly reason: string
}

// FlowgraphOverlayCable connects two placed Flowgraph nodes in 3D.
export interface FlowgraphOverlayCable {
  readonly id: string
  readonly connectionId: string
  readonly fromNodeId: string
  readonly toNodeId: string
  readonly fromFrameKey: string
  readonly toFrameKey: string
  readonly from: Point
  readonly to: Point
}

// ResolvedFlowgraphOverlay is the complete spatial projection of a Flowgraph
// over a Scene: placed nodes at their hosts, cables between placed nodes, and
// unplaced nodes listed separately.
export interface ResolvedFlowgraphOverlay {
  readonly flowgraphKey: string
  readonly flowgraphName: string
  readonly placed: readonly PlacedFlowgraphNode[]
  readonly unplaced: readonly UnplacedFlowgraphNode[]
  readonly cables: readonly FlowgraphOverlayCable[]
}

// sceneFlowgraphLayer returns the Scene's Flowgraph layer, if any.
export function sceneFlowgraphLayer(
  scene: Scene | null | undefined,
): { id: string; flowgraphKey: string } | null {
  const layer = scene?.layers?.find((entry) => entry.body?.case === 'flowgraph')
  if (layer?.body?.case !== 'flowgraph') return null
  const flowgraphKey = layer.body.value.flowgraphKey?.trim() ?? ''
  if (!flowgraphKey) return null
  return { id: layer.id || FLOWGRAPH_LAYER_ID, flowgraphKey }
}

// unquoteNodeId decodes a Go strconv.Quote placement quad label into the
// graph-local node ID.
export function unquoteNodeId(label: string): string {
  if (label.length >= 2 && label.startsWith('"') && label.endsWith('"')) {
    try {
      const parsed: unknown = JSON.parse(label)
      if (typeof parsed === 'string') return parsed
    } catch {
      return label.slice(1, -1)
    }
  }
  return label
}

const placementKindOrder: Record<FlowgraphHostKind, number> = {
  device: 1,
  actor: 2,
  'actor-template': 3,
}

function placementKindForPred(predicate: string): FlowgraphHostKind | null {
  switch (predicate) {
    case DEVICE_PLACEMENT_PRED:
      return 'device'
    case ACTOR_PLACEMENT_PRED:
      return 'actor'
    case ACTOR_TEMPLATE_PLACEMENT_PRED:
      return 'actor-template'
    default:
      return null
  }
}

function defaultHostType(kind: FlowgraphHostKind): string {
  return kind === 'device' ? DeviceTypeID : ''
}

// edgeLimit bounds outgoing placement quads read for one Flowgraph.
const edgeLimit = 10_000

// flowgraphOverlaySource watches one Flowgraph object and its outgoing
// placement edges in one KeyedSet without polling.
export function flowgraphOverlaySource(
  flowgraphKey: string,
): KeyedSetSource<FlowgraphOverlayData> {
  const subjectPattern = changePattern({ subject: keyToIRI(flowgraphKey) })
  return {
    members: { keys: [flowgraphKey], patterns: [subjectPattern] },
    list: async () => [flowgraphKey],
    names: (keys) => ({
      keys,
      patterns: keys.map((key) => changePattern({ subject: keyToIRI(key) })),
    }),
    route: (change) => {
      const touched = new Set<string>()
      for (const key of change.keys ?? []) {
        if (key === flowgraphKey) touched.add(flowgraphKey)
      }
      for (const quad of change.quads ?? []) {
        if (iriToKey(quad.subject ?? '') === flowgraphKey) {
          touched.add(flowgraphKey)
        }
      }
      return { list: false, keys: [...touched] }
    },
    read: async function* (tx, keys, signal) {
      if (keys.length === 0) return
      const placements = await readFlowgraphPlacements(tx, flowgraphKey, signal)
      const hostTypes = await readHostTypes(tx, placements, signal)
      for await (const page of tx.getObjectBodyPages([flowgraphKey], signal)) {
        const body = page.bodies?.[0]
        if (!body?.exists || !body.body) {
          yield { seqno: page.worldSeqno, rows: [[flowgraphKey, undefined]] }
          return
        }
        const flowgraph = Flowgraph.fromBinary(body.body)
        yield {
          seqno: page.worldSeqno,
          rows: [
            [
              flowgraphKey,
              {
                flowgraphKey,
                flowgraph,
                placements,
                hostTypes,
              },
            ],
          ],
        }
      }
    },
  }
}

async function readFlowgraphPlacements(
  tx: KeyedSetReader,
  flowgraphKey: string,
  signal: AbortSignal,
): Promise<Map<string, FlowgraphHostPlacement[]>> {
  const resp = await tx.listGraphEdgeBuckets([flowgraphKey], edgeLimit, {
    direction: GraphEdgeBucketDirection.OUT,
    abortSignal: signal,
  })
  const bucket = resp.buckets?.[0]
  if (bucket?.outgoingTruncated) {
    throw new Error(
      `Flowgraph ${flowgraphKey} exceeds ${edgeLimit} outgoing edges.`,
    )
  }
  const byNode = new Map<string, FlowgraphHostPlacement[]>()
  for (const quad of bucket?.outgoing ?? []) {
    const kind = placementKindForPred(quad.predicate ?? '')
    if (!kind) continue
    const obj = quad.obj ?? ''
    if (!isIRI(obj)) continue
    const nodeId = unquoteNodeId(quad.label ?? '')
    if (!nodeId) continue
    const objectKey = iriToKey(obj)
    if (!objectKey) continue
    const list = byNode.get(nodeId) ?? []
    list.push({ kind, objectKey })
    byNode.set(nodeId, list)
  }
  for (const [nodeId, copies] of byNode) {
    copies.sort(
      (a, b) =>
        placementKindOrder[a.kind] - placementKindOrder[b.kind] ||
        a.objectKey.localeCompare(b.objectKey),
    )
    const unique: FlowgraphHostPlacement[] = []
    for (const copy of copies) {
      const prev = unique.at(-1)
      if (
        prev &&
        prev.kind === copy.kind &&
        prev.objectKey === copy.objectKey
      ) {
        continue
      }
      unique.push(copy)
    }
    byNode.set(nodeId, unique)
  }
  return byNode
}

async function readHostTypes(
  tx: KeyedSetReader,
  placements: ReadonlyMap<string, readonly FlowgraphHostPlacement[]>,
  signal: AbortSignal,
): Promise<Map<string, string>> {
  const types = new Map<string, string>()
  const lookupKeys = new Set<string>()
  for (const copies of placements.values()) {
    for (const copy of copies) {
      if (copy.kind === 'device') {
        types.set(copy.objectKey, DeviceTypeID)
      } else {
        lookupKeys.add(copy.objectKey)
      }
    }
  }
  if (lookupKeys.size === 0) return types
  const keys = [...lookupKeys]
  const resp = await tx.listGraphEdgeBuckets(keys, 16, {
    predicate: TypePred,
    direction: GraphEdgeBucketDirection.OUT,
    abortSignal: signal,
  })
  for (const [i, bucket] of (resp.buckets ?? []).entries()) {
    const typeQuad = bucket.outgoing?.[0]
    if (typeQuad?.obj) {
      types.set(keys[i], typeIDFromIRI(typeQuad.obj))
    }
  }
  return types
}

// hostPositionsFromMarkers extracts each placed Scene object's position and
// frame key, omitting objects whose live recording is currently in a gap.
export function hostPositionsFromMarkers(
  markers: readonly FrameMarker[],
): Map<string, HostPosition> {
  const positions = new Map<string, HostPosition>()
  const vec = new Vector3()
  for (const marker of markers) {
    if (marker.live === 'gap') continue
    if (positions.has(marker.objectKey)) continue
    vec.setFromMatrixPosition(marker.matrix)
    positions.set(marker.objectKey, {
      frameKey: marker.frameKey,
      position: [vec.x, vec.y, vec.z],
      objectType: marker.objectType,
    })
  }
  return positions
}

// resolveFlowgraphOverlay maps every node of data to its host's position in
// the Scene, listing any node without a known host position instead of placing
// it, and connecting only pairs of placed nodes with cables.
export function resolveFlowgraphOverlay(
  data: FlowgraphOverlayData,
  hostPositions: ReadonlyMap<string, HostPosition>,
): ResolvedFlowgraphOverlay {
  const placed: PlacedFlowgraphNode[] = []
  const unplaced: UnplacedFlowgraphNode[] = []
  const placedByNode = new Map<string, PlacedFlowgraphNode[]>()
  const nodeIds = Object.keys(data.flowgraph.nodes ?? {}).toSorted()

  for (const nodeId of nodeIds) {
    const node = data.flowgraph.nodes?.[nodeId]
    const typeId = node?.typeId ?? ''
    const copies = data.placements.get(nodeId) ?? []
    if (copies.length === 0) {
      unplaced.push({
        id: nodeId,
        nodeId,
        typeId,
        hostKey: null,
        hostType: '',
        reason: 'No host assigned',
      })
      continue
    }
    const replicated = copies.length > 1
    for (const copy of copies) {
      const id = replicated ? `${nodeId}@${copy.objectKey}` : nodeId
      const hostPos = hostPositions.get(copy.objectKey)
      const hostType =
        hostPos?.objectType ||
        data.hostTypes.get(copy.objectKey) ||
        defaultHostType(copy.kind)
      if (!hostPos) {
        unplaced.push({
          id,
          nodeId,
          typeId,
          hostKey: copy.objectKey,
          hostType,
          reason: 'Host has no position in this Scene',
        })
        continue
      }
      const entry: PlacedFlowgraphNode = {
        id,
        nodeId,
        typeId,
        hostKey: copy.objectKey,
        hostType,
        hostFrameKey: hostPos.frameKey,
        position: hostPos.position,
      }
      placed.push(entry)
      const list = placedByNode.get(nodeId) ?? []
      list.push(entry)
      placedByNode.set(nodeId, list)
    }
  }

  const cables: FlowgraphOverlayCable[] = []
  const connIds = Object.keys(data.flowgraph.connections ?? {}).toSorted()
  for (const connectionId of connIds) {
    const conn = data.flowgraph.connections?.[connectionId]
    const fromNodeId = conn?.outputNode ?? ''
    const toNodeId = conn?.inputNode ?? ''
    if (!fromNodeId || !toNodeId) continue
    const fromNodes = placedByNode.get(fromNodeId) ?? []
    const toNodes = placedByNode.get(toNodeId) ?? []
    for (const from of fromNodes) {
      for (const to of toNodes) {
        cables.push({
          id: `${connectionId}:${from.id}->${to.id}`,
          connectionId,
          fromNodeId,
          toNodeId,
          fromFrameKey: from.hostFrameKey,
          toFrameKey: to.hostFrameKey,
          from: from.position,
          to: to.position,
        })
      }
    }
  }

  return {
    flowgraphKey: data.flowgraphKey,
    flowgraphName: data.flowgraph.name || data.flowgraphKey,
    placed,
    unplaced,
    cables,
  }
}
