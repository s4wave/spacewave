import {
  FlowgraphPlacementKind,
  FlowgraphRequirements,
  type FlowgraphNode,
  type UpdateFlowgraphRequest,
} from '@s4wave/sdk/flowgraph/flowgraph.pb.js'

import {
  nodeRequirements,
  nodeStep,
  type FlowgraphGraph,
  type GraphNode,
} from './flowgraphGraph.js'

/** newNodeId names an added node after its template, unique in the graph. */
export function newNodeId(name: string, graph: FlowgraphGraph): string {
  const base =
    name
      .toLowerCase()
      .replace(/[^a-z0-9]+/g, '-')
      .replace(/^-|-$/g, '') || 'node'
  if (!graph.byId.has(base)) return base
  let n = 2
  while (graph.byId.has(`${base}-${n}`)) n++
  return `${base}-${n}`
}

// NodeSettings are a node's fields as the form holds them.
export interface NodeSettings {
  objectKey: string
  deviceKey: string
  // labels holds one key=value per line that a Device must have to take the
  // node.
  labels: string
  // subgraph is the Flowgraph the Step runs.
  subgraph: string
  // parameters holds one key=value per line.
  parameters: string
}

// SettingsPairs are the settings that hold key=value lines, parsed.
export interface SettingsPairs {
  labels: Record<string, string>
  parameters: Record<string, string>
}

/** takesLabels reports whether a Device may take the node by its labels. */
export function takesLabels(node: GraphNode): boolean {
  return node.kind === 'standing'
}

/** takesSubgraph reports whether the node is a Step that may run a Flowgraph. */
export function takesSubgraph(node: GraphNode): boolean {
  const step = nodeStep(node.node)
  return !!step && !step.target?.exec?.controller?.id
}

// pairLines writes a map as one key=value per line.
function pairLines(pairs: Record<string, string> | undefined): string {
  return Object.entries(pairs ?? {})
    .map(([key, value]) => `${key}=${value}`)
    .join('\n')
}

// nodeDevice is the one Device a node is placed on, or empty.
function nodeDevice(node: GraphNode): string {
  const devices = node.copies.filter(
    (copy) => copy.kind === FlowgraphPlacementKind.DEVICE,
  )
  return devices.length === 1 ? (devices[0]?.objectKey ?? '') : ''
}

// nodeSettings reads the form's fields from a node.
export function nodeSettings(node: GraphNode): NodeSettings {
  return {
    objectKey: node.node.objectKey ?? '',
    deviceKey: nodeDevice(node),
    labels: pairLines(nodeRequirements(node.node)?.matchLabels),
    subgraph: nodeStep(node.node)?.compositeFlowgraphKey ?? '',
    parameters: pairLines(node.node.parameters),
  }
}

/** parsePairs reads one key=value per line, or says which line is not. */
export function parsePairs(
  text: string,
): { pairs: Record<string, string> } | { error: string } {
  const pairs: Record<string, string> = {}
  for (const line of text.split('\n')) {
    if (!line.trim()) continue
    const at = line.indexOf('=')
    if (at < 1) return { error: `Write "${line.trim()}" as name=value` }
    pairs[line.slice(0, at).trim()] = line.slice(at + 1).trim()
  }
  return { pairs }
}

// editedNode is the node with the form's object, labels, subgraph and
// parameters. Clearing the labels drops requirements that ask for nothing else.
// Unchanged labels keep the requirements as they are.
function editedNode(
  node: GraphNode,
  settings: NodeSettings,
  { labels, parameters }: SettingsPairs,
): FlowgraphNode {
  const next: FlowgraphNode = {
    ...node.node,
    objectKey: settings.objectKey,
    parameters,
  }
  const step = nodeStep(node.node)
  if (step && settings.subgraph !== (step.compositeFlowgraphKey ?? '')) {
    next.step_presence = {
      case: 'step',
      value: { ...step, compositeFlowgraphKey: settings.subgraph },
    }
  }
  if (settings.labels === nodeSettings(node).labels) return next
  const needs = { ...nodeRequirements(node.node), matchLabels: labels }
  next.requirements_presence =
    FlowgraphRequirements.toBinary(needs).length > 0
      ? { case: 'requirements', value: needs }
      : undefined
  return next
}

/**
 * settingsEdit is the update that writes a node's changed settings against the
 * revision the form was filled from, so it never replaces a newer edit. The
 * placement is written only when the Device changed, which keeps the copies of
 * a node placed by requirements.
 */
export function settingsEdit(
  node: GraphNode,
  settings: NodeSettings,
  pairs: SettingsPairs,
  revision: bigint,
): UpdateFlowgraphRequest {
  const edit: UpdateFlowgraphRequest = {
    expectedRevision: revision,
    setNodes: {
      [node.id]: editedNode(node, settings, pairs),
    },
  }
  if (settings.deviceKey === nodeDevice(node)) return edit
  if (!settings.deviceKey) {
    return { ...edit, removePlacementNodeIds: [node.id] }
  }
  return {
    ...edit,
    setPlacements: {
      [node.id]: {
        copies: [
          {
            kind: FlowgraphPlacementKind.DEVICE,
            objectKey: settings.deviceKey,
          },
        ],
      },
    },
  }
}
