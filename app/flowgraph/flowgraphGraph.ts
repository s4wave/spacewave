import {
  FlowgraphBindingState,
  FlowgraphPortDirection,
  type FlowgraphBinding,
  type FlowgraphNode,
  type FlowgraphPlacement,
  type FlowgraphPort,
  type FlowgraphRequirements,
  type FlowgraphSnapshot,
  type FlowgraphStep,
} from '@s4wave/sdk/flowgraph/flowgraph.pb.js'

// nodeStep returns a node's Step payload when present.
export function nodeStep(node: FlowgraphNode): FlowgraphStep | undefined {
  return node.step_presence?.case === 'step'
    ? node.step_presence.value
    : undefined
}

// nodeRequirements returns a node's placement requirements when present.
export function nodeRequirements(
  node: FlowgraphNode,
): FlowgraphRequirements | undefined {
  return node.requirements_presence?.case === 'requirements'
    ? node.requirements_presence.value
    : undefined
}

// GraphNodeKind is the role a node plays on the patch bay. It picks the
// node's header color and label.
export type GraphNodeKind =
  | 'step'
  | 'composite'
  | 'source'
  | 'sink'
  | 'standing'

// PortRef names one port on one node.
export interface PortRef {
  nodeId: string
  port: string
}

// GraphPort is one socket on a node: an authored port, a port the node's
// bound object declares, or a port a cable names that neither declares.
export interface GraphPort {
  name: string
  typeId: string
  condition: string
  // missing marks a port a cable names that the node does not declare now,
  // such as a bound object's port while the object is unavailable.
  missing: boolean
}

// GraphRow is one fact line in a node's body. Each row is one ROW_HEIGHT.
export type GraphRow =
  | { kind: 'subgraph'; key: string }
  | {
      kind: 'object'
      key: string
      reads: boolean
      state: FlowgraphBindingState | null
    }
  | { kind: 'placement'; copies: FlowgraphPlacement[] }
  | { kind: 'requires'; text: string }

// GraphNode is a node with everything the canvas and inspector show.
export interface GraphNode {
  id: string
  node: FlowgraphNode
  kind: GraphNodeKind
  kindLabel: string
  inputs: GraphPort[]
  outputs: GraphPort[]
  rows: GraphRow[]
  binding: FlowgraphBinding | null
  copies: FlowgraphPlacement[]
}

// GraphCable is one connection from an output port to an input port.
export interface GraphCable {
  id: string
  from: PortRef
  to: PortRef
  typeId: string
}

// FlowgraphGraph is the patch bay derived from one snapshot.
export interface FlowgraphGraph {
  nodes: GraphNode[]
  byId: Map<string, GraphNode>
  cables: GraphCable[]
}

/**
 * buildGraph derives the patch bay from a snapshot. A node's ports are its
 * authored ports, with a BOUND object's declared ports replacing and
 * extending them, the same lookup the Flowgraph validator applies to cables.
 * A cable whose node exists but whose port is not declared gets a missing
 * port, so the cable still draws. A cable to an absent node cannot pass
 * validation and is dropped.
 */
export function buildGraph(snapshot: FlowgraphSnapshot): FlowgraphGraph {
  const authored = snapshot.state?.nodes ?? {}
  const connections = snapshot.state?.connections ?? {}
  const placements = snapshot.placements ?? {}
  const bindings = snapshot.bindings ?? {}

  // Derive each node's kind, ports and body rows.
  const nodes: GraphNode[] = []
  const byId = new Map<string, GraphNode>()
  for (const id of Object.keys(authored).sort()) {
    const node = authored[id]!
    const binding = bindings[id] ?? null
    const copies = placements[id]?.copies ?? []
    const ports = effectivePorts(node, binding)
    const kind = nodeKind(node)
    const graphNode: GraphNode = {
      id,
      node,
      kind,
      kindLabel: kindLabel(kind, node),
      inputs: ports
        .filter((p) => p.direction === FlowgraphPortDirection.INPUT)
        .map(toGraphPort),
      outputs: ports
        .filter((p) => p.direction === FlowgraphPortDirection.OUTPUT)
        .map(toGraphPort),
      rows: nodeRows(node, binding, copies),
      binding,
      copies,
    }
    nodes.push(graphNode)
    byId.set(id, graphNode)
  }

  // Resolve each cable to its sockets, adding a missing socket where needed.
  const cables: GraphCable[] = []
  for (const id of Object.keys(connections).sort()) {
    const c = connections[id]!
    const out = byId.get(c.outputNode ?? '')
    const inp = byId.get(c.inputNode ?? '')
    if (!out || !inp) continue
    const outPort = ensurePort(out.outputs, c.outputPort ?? '')
    const inPort = ensurePort(inp.inputs, c.inputPort ?? '')
    cables.push({
      id,
      from: { nodeId: out.id, port: outPort.name },
      to: { nodeId: inp.id, port: inPort.name },
      typeId: outPort.typeId || inPort.typeId,
    })
  }
  return { nodes, byId, cables }
}

/**
 * canConnect reports whether a cable from an output to an input would pass
 * the Flowgraph validator: different nodes, declared ports of one type, and
 * no identical cable already.
 */
export function canConnect(
  graph: FlowgraphGraph,
  from: PortRef,
  to: PortRef,
): boolean {
  if (from.nodeId === to.nodeId) return false
  const out = findPort(graph, from, 'out')
  const inp = findPort(graph, to, 'in')
  if (!out || !inp || out.missing || inp.missing) return false
  if (out.typeId !== inp.typeId) return false
  return !graph.cables.some(
    (c) =>
      c.from.nodeId === from.nodeId &&
      c.from.port === from.port &&
      c.to.nodeId === to.nodeId &&
      c.to.port === to.port,
  )
}

// findPort returns the socket a PortRef names on the given side.
export function findPort(
  graph: FlowgraphGraph,
  ref: PortRef,
  side: 'in' | 'out',
): GraphPort | undefined {
  const node = graph.byId.get(ref.nodeId)
  const ports = side === 'in' ? node?.inputs : node?.outputs
  return ports?.find((p) => p.name === ref.port)
}

// cableId is the connection ID the editor writes for a new cable.
export function cableId(from: PortRef, to: PortRef): string {
  return `${from.nodeId}.${from.port}->${to.nodeId}.${to.port}`
}

// effectivePorts lists authored ports in order, each replaced by the bound
// object's port of the same name, then the object's other ports.
function effectivePorts(
  node: FlowgraphNode,
  binding: FlowgraphBinding | null,
): FlowgraphPort[] {
  const authored = node.ports ?? []
  if (binding?.state !== FlowgraphBindingState.BOUND) return authored
  const declared = new Map((binding.ports ?? []).map((p) => [p.name ?? '', p]))
  const result = authored.map((p) => declared.get(p.name ?? '') ?? p)
  const seen = new Set(authored.map((p) => p.name ?? ''))
  for (const [name, p] of declared) {
    if (!seen.has(name)) result.push(p)
  }
  return result
}

// toGraphPort converts a declared port to a socket.
function toGraphPort(p: FlowgraphPort): GraphPort {
  return {
    name: p.name ?? '',
    typeId: p.typeId ?? '',
    condition: p.condition ?? '',
    missing: false,
  }
}

// ensurePort returns the named socket, appending a missing one if absent.
function ensurePort(ports: GraphPort[], name: string): GraphPort {
  const found = ports.find((p) => p.name === name)
  if (found) return found
  const port: GraphPort = { name, typeId: '', condition: '', missing: true }
  ports.push(port)
  return port
}

// EVENT_SOURCE_NODE and OBJECT_SINK_NODE are Flowgraph node types, the
// FlowgraphNode.type_id values sdk/flowgraph/flowgraph.go owns as
// EventSourceNodeTypeID and ObjectSinkNodeTypeID. They select a node's
// behavior inside a Flowgraph and name no World object or operation, so no
// .proto declares them and protoc-gen-es-typeid generates no constant.
export const EVENT_SOURCE_NODE = 'flowgraph/event-source'
export const OBJECT_SINK_NODE = 'flowgraph/object-sink'

// nodeKind classifies a node by its Step and node type.
function nodeKind(node: FlowgraphNode): GraphNodeKind {
  const step = nodeStep(node)
  if (step?.compositeFlowgraphKey) return 'composite'
  if (step) return 'step'
  if (node.typeId === EVENT_SOURCE_NODE) return 'source'
  if (node.typeId === OBJECT_SINK_NODE) return 'sink'
  return 'standing'
}

// NODE_TYPE_LABEL names the built-in standing node types of
// sdk/flowgraph/flowgraph.go for people.
const NODE_TYPE_LABEL: Record<string, string> = {
  'tcp-port': 'TCP port',
  'local-port': 'Local port',
  'checkout-root': 'Checkout root',
  camera: 'Camera',
  'track-relay': 'Track relay',
  display: 'Display',
  'remote-shell': 'Remote shell',
  'ssh-client': 'SSH client',
  'forge-worker': 'Forge worker',
}

// nodeTypeLabel names a standing node's type: a built-in type by its
// label, and a plugin type by the last segment of its ID in sentence case,
// such as "Splat trainer" for "scene/splat-trainer".
export function nodeTypeLabel(typeId: string): string {
  if (!typeId) return 'Standing node'
  const known = NODE_TYPE_LABEL[typeId]
  if (known) return known
  const tail = (typeId.split('/').pop() ?? typeId).replace(/[-_]+/g, ' ')
  return tail.charAt(0).toUpperCase() + tail.slice(1)
}

// kindLabel is the header's short description of the node.
function kindLabel(kind: GraphNodeKind, node: FlowgraphNode): string {
  switch (kind) {
    case 'composite':
      return 'Composite step'
    case 'step':
      return 'Step'
    case 'source':
      return 'Event source'
    case 'sink':
      return 'Object sink'
    case 'standing':
      return nodeTypeLabel(node.typeId ?? '')
  }
}

// nodeRows lists the body facts the node card shows, in order.
function nodeRows(
  node: FlowgraphNode,
  binding: FlowgraphBinding | null,
  copies: FlowgraphPlacement[],
): GraphRow[] {
  const rows: GraphRow[] = []
  const composite = nodeStep(node)?.compositeFlowgraphKey
  if (composite) rows.push({ kind: 'subgraph', key: composite })
  if (node.objectKey) {
    rows.push({
      kind: 'object',
      key: node.objectKey,
      reads: node.reads ?? false,
      state: binding?.state ?? null,
    })
  }
  if (copies.length > 0) rows.push({ kind: 'placement', copies })
  const req = nodeRequirements(node)
  if (req && copies.length === 0) {
    rows.push({ kind: 'requires', text: requirementsText(req) })
  }
  return rows
}

// requirementsText summarizes a requirement-placed node's needs.
export function requirementsText(req: FlowgraphRequirements): string {
  const parts = [`${req.replicas || 1}×`]
  if (req.runtimeBackend) parts.push(req.runtimeBackend)
  for (const [k, v] of Object.entries(req.matchLabels ?? {})) {
    parts.push(`${k}=${v}`)
  }
  return parts.join(' ')
}
