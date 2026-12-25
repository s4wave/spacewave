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
      let hiddenCount = 0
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
        if (hidden.has(graphLinkIdentityKey(identity))) {
          hiddenCount += 1
          continue
        }
        const identityKey = graphLinkIdentityKey(identity)
        if (emitted.has(identityKey)) continue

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
          hiddenCount: 0,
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
      for (const edge of visible) {
        edges.push({ ...edge, hiddenCount })
      }
    },
  )
  return edges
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
