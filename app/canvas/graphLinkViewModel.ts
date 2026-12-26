import type { Quad } from '@go/github.com/s4wave/spacewave/db/block/quad/quad.pb.js'
import { iriToKey, keyToIRI } from '@s4wave/sdk/world/graph-utils.js'
import { getObjectTypeLabel } from '@s4wave/web/space/object-tree.js'

import {
  graphLinkPredicatePolicy,
  type GraphLinkPredicatePolicy,
} from './graphLinkPolicy.js'
import type {
  CanvasNodeData,
  EphemeralEdge,
  HiddenGraphLinkData,
} from './types.js'

// stubGap is how far past its node a stub's label starts, and stubRowHeight is
// the distance between the labels stacked there, both in canvas pixels.
const stubGap = 60
export const stubRowHeight = 34

// Rect is an area of the canvas, in canvas pixels.
export interface Rect {
  x: number
  y: number
  width: number
  height: number
}

// linkLabelRect is the area that holds a link's label and its buttons, or the
// control that shows hidden links, for the canvas point it is placed at.
export function linkLabelRect(x: number, y: number): Rect {
  return { x: x - 12, y: y - 13, width: 260, height: 26 }
}

// getNodeCenter returns the center coordinates of a node.
export function getNodeCenter(node: CanvasNodeData): {
  cx: number
  cy: number
} {
  return { cx: node.x + node.width / 2, cy: node.y + node.height / 2 }
}

// PlacedGraphLink is a graph link with the canvas points it is drawn between
// and the point its label is placed at.
export interface PlacedGraphLink {
  edge: EphemeralEdge
  from: { cx: number; cy: number }
  to: { cx: number; cy: number }
  actionX: number
  actionY: number
  // hasTarget is true when the linked object is on the canvas.
  hasTarget: boolean
}

// placeGraphLinks places the links whose nodes are on the canvas. Labels
// between the same two nodes stack rather than cover each other.
export function placeGraphLinks(
  edges: EphemeralEdge[],
  nodes: Map<string, CanvasNodeData>,
): PlacedGraphLink[] {
  const placed: PlacedGraphLink[] = []
  // rows counts the labels already placed between each pair of nodes.
  const rows = new Map<string, number>()
  for (const edge of edges) {
    const source = nodes.get(edge.sourceNodeId)
    if (!source) continue
    const from = getNodeCenter(source)

    // Label a link between two nodes at its middle.
    const target = edge.targetNodeId ? nodes.get(edge.targetNodeId) : undefined
    if (target) {
      const to = getNodeCenter(target)
      const pair = [edge.sourceNodeId, edge.targetNodeId].sort().join(' ')
      const row = rows.get(pair) ?? 0
      rows.set(pair, row + 1)
      placed.push({
        edge,
        from,
        to,
        actionX: (from.cx + to.cx) / 2,
        actionY: (from.cy + to.cy) / 2 + row * stubRowHeight,
        hasTarget: true,
      })
      continue
    }

    // Label a link to an object off the canvas at the end of its stub.
    if (edge.stubX === undefined || edge.stubY === undefined) continue
    placed.push({
      edge,
      from,
      to: { cx: edge.stubX, cy: edge.stubY },
      actionX: edge.stubX,
      actionY: edge.stubY,
      hasTarget: false,
    })
  }
  return placed
}

export interface SelectedGraphNode {
  nodeId: string
  node: CanvasNodeData
  iri: string
}

export interface GraphLookupResult {
  selected: SelectedGraphNode
  outgoing: Quad[]
  incoming: Quad[]
  outgoingTruncated?: boolean
  incomingTruncated?: boolean
}

export interface BuildGraphLinkViewModelOptions {
  hiddenGraphLinks?: HiddenGraphLinkData[]
  policy?: GraphLinkPredicatePolicy
}

function graphLinkRenderKey(
  sourceNodeId: string,
  direction: 'out' | 'in',
  subject: string,
  predicate: string,
  object: string,
  label: string,
): string {
  return JSON.stringify([
    sourceNodeId,
    direction,
    subject,
    predicate,
    object,
    label,
  ])
}

function graphLinkIdentityKey(link: HiddenGraphLinkData): string {
  return JSON.stringify([
    link.subject,
    link.predicate,
    link.object,
    link.label ?? '',
  ])
}

export function getSelectedGraphNodes(
  selectedNodeIds: Set<string>,
  nodes: Map<string, CanvasNodeData>,
): SelectedGraphNode[] {
  const selected: SelectedGraphNode[] = []
  for (const nodeId of selectedNodeIds) {
    const node = nodes.get(nodeId)
    if (node && node.type === 'world_object' && node.objectKey) {
      selected.push({
        nodeId,
        node,
        iri: keyToIRI(node.objectKey),
      })
    }
  }
  return selected
}

export function buildGraphLinkViewModel(
  results: GraphLookupResult[],
  nodesByObjectKey: Map<string, string>,
  opts: BuildGraphLinkViewModelOptions = {},
): EphemeralEdge[] {
  const edges: EphemeralEdge[] = []
  const hidden = new Set(
    (opts.hiddenGraphLinks ?? []).map(graphLinkIdentityKey),
  )
  const emitted = new Set<string>()
  const policy = opts.policy ?? graphLinkPredicatePolicy

  results.forEach(
    (
      { selected, outgoing, incoming, outgoingTruncated, incomingTruncated },
      sourceGroupIndex,
    ) => {
      const quads = [...outgoing, ...incoming]
      let sourceGroupOffset = 0
      const visible: EphemeralEdge[] = []

      for (const q of quads) {
        const subject = q.subject ?? ''
        const predicate = q.predicate ?? ''
        const object = q.obj ?? ''
        const label = q.label ?? ''
        if (!subject || !predicate || !object) continue
        if (subject !== selected.iri && object !== selected.iri) continue

        const identity: HiddenGraphLinkData = {
          subject,
          predicate,
          object,
          label: label || undefined,
        }
        const identityKey = graphLinkIdentityKey(identity)
        if (hidden.has(identityKey) || emitted.has(identityKey)) continue

        const policyResult = policy.classify(identity)
        if (!policyResult.viewable) continue
        emitted.add(identityKey)

        const direction = subject === selected.iri ? 'out' : 'in'
        const linkedIri = direction === 'out' ? object : subject
        const linkedObjectKey = iriToKey(linkedIri)
        const targetNodeId = nodesByObjectKey.get(linkedObjectKey)

        visible.push({
          renderKey: graphLinkRenderKey(
            selected.nodeId,
            direction,
            subject,
            predicate,
            object,
            label,
          ),
          subject,
          predicate,
          object,
          label: label || undefined,
          sourceNodeId: selected.nodeId,
          sourceObjectKey: selected.node.objectKey ?? '',
          sourceGroupKey: selected.nodeId,
          sourceGroupIndex,
          sourceGroupOffset,
          outgoingTruncated: outgoingTruncated ?? false,
          incomingTruncated: incomingTruncated ?? false,
          direction,
          linkedObjectKey,
          linkedObjectLabel: linkedObjectKey,
          hideable: policyResult.hideable,
          userRemovable: policyResult.userRemovable,
          protected: policyResult.protected,
          ownerManaged: policyResult.ownerManaged,
          targetNodeId,
          stubX: undefined,
          stubY: undefined,
        })
        sourceGroupOffset += 1
      }

      // Stack the labels of objects that are not on the canvas beside the
      // node, centered on it, so none covers another.
      const { x, y, width, height } = selected.node
      const stubs = visible.filter((edge) => !edge.targetNodeId)
      stubs.forEach((edge, row) => {
        edge.stubX = x + width + stubGap
        edge.stubY =
          y + height / 2 + (row - (stubs.length - 1) / 2) * stubRowHeight
      })
      edges.push(...visible)
    },
  )
  return edges
}

// HiddenGraphLinkGroup is a selected node's hidden links, and the canvas point
// beside the node where the control that shows them again starts.
export interface HiddenGraphLinkGroup {
  nodeId: string
  links: HiddenGraphLinkData[]
  x: number
  y: number
}

// groupHiddenGraphLinks finds the hidden links of each selected node and places
// each group under the node's stacked stub labels, or beside the node's middle
// when it has none.
export function groupHiddenGraphLinks(
  selected: SelectedGraphNode[],
  hiddenGraphLinks: HiddenGraphLinkData[],
  edges: EphemeralEdge[],
): HiddenGraphLinkGroup[] {
  return selected.flatMap(({ nodeId, node, iri }) => {
    const links = hiddenGraphLinks.filter(
      (link) => link.subject === iri || link.object === iri,
    )
    if (links.length === 0) return []
    const stubRows = edges.flatMap((edge) =>
      edge.sourceNodeId === nodeId && edge.stubY !== undefined
        ? [edge.stubY]
        : [],
    )
    return [
      {
        nodeId,
        links,
        x: node.x + node.width + stubGap,
        y: stubRows.length
          ? Math.max(...stubRows) + stubRowHeight
          : node.y + node.height / 2,
      },
    ]
  })
}

// withLinkedObjectTypes labels each edge with its linked object's type from
// types, a map of object key to type ID.
export function withLinkedObjectTypes(
  edges: EphemeralEdge[],
  types: Map<string, string>,
): EphemeralEdge[] {
  return edges.map((edge) => {
    const type = types.get(edge.linkedObjectKey)
    return type
      ? {
          ...edge,
          linkedObjectType: type,
          linkedObjectTypeLabel: getObjectTypeLabel(type),
        }
      : edge
  })
}
