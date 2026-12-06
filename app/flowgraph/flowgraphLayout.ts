import type { FlowgraphGraph, GraphNode, PortRef } from './flowgraphGraph.js'

// Point is a position in graph coordinates, before the viewport transform.
export interface Point {
  x: number
  y: number
}

// Rect is a box in graph coordinates.
export interface Rect {
  x: number
  y: number
  width: number
  height: number
}

// The node card's geometry. The card renders with these sizes so the
// layout and the socket anchors agree with the DOM without measuring it.
export const NODE_WIDTH = 248
export const HEADER_HEIGHT = 36
export const ROW_HEIGHT = 24
export const SECTION_PAD = 8
export const PORT_ROW_HEIGHT = 28

// COLUMN_GAP and NODE_GAP separate layout columns and stacked nodes.
const COLUMN_GAP = 112
const NODE_GAP = 40

// ORDER_SWEEPS is how many alternating barycenter passes order each column.
const ORDER_SWEEPS = 4

// bodyHeight is the height of a node's fact rows section.
export function bodyHeight(node: GraphNode): number {
  return node.rows.length === 0
    ? 0
    : node.rows.length * ROW_HEIGHT + 2 * SECTION_PAD
}

// portsHeight is the height of a node's socket section.
export function portsHeight(node: GraphNode): number {
  const rows = Math.max(node.inputs.length, node.outputs.length)
  return rows === 0 ? 0 : rows * PORT_ROW_HEIGHT + 2 * SECTION_PAD
}

// nodeHeight is the rendered height of a node card.
export function nodeHeight(node: GraphNode): number {
  return Math.max(
    HEADER_HEIGHT + bodyHeight(node) + portsHeight(node),
    HEADER_HEIGHT + ROW_HEIGHT + 2 * SECTION_PAD,
  )
}

// portOffsetY is a socket's center below the node's top edge.
export function portOffsetY(node: GraphNode, index: number): number {
  return (
    HEADER_HEIGHT +
    bodyHeight(node) +
    SECTION_PAD +
    index * PORT_ROW_HEIGHT +
    PORT_ROW_HEIGHT / 2
  )
}

/**
 * socketPoint is the graph position of a socket's pin: inputs on the node's
 * left edge, outputs on its right edge. It returns null for an unknown node
 * or port.
 */
export function socketPoint(
  graph: FlowgraphGraph,
  positions: Map<string, Point>,
  ref: PortRef,
  side: 'in' | 'out',
): Point | null {
  const node = graph.byId.get(ref.nodeId)
  const pos = positions.get(ref.nodeId)
  if (!node || !pos) return null
  const ports = side === 'in' ? node.inputs : node.outputs
  const index = ports.findIndex((p) => p.name === ref.port)
  if (index < 0) return null
  return {
    x: side === 'in' ? pos.x : pos.x + NODE_WIDTH,
    y: pos.y + portOffsetY(node, index),
  }
}

// graphBounds is the box around every node, or null for an empty graph.
export function graphBounds(
  graph: FlowgraphGraph,
  positions: Map<string, Point>,
): Rect | null {
  let minX = Infinity
  let minY = Infinity
  let maxX = -Infinity
  let maxY = -Infinity
  for (const node of graph.nodes) {
    const p = positions.get(node.id)
    if (!p) continue
    minX = Math.min(minX, p.x)
    minY = Math.min(minY, p.y)
    maxX = Math.max(maxX, p.x + NODE_WIDTH)
    maxY = Math.max(maxY, p.y + nodeHeight(node))
  }
  if (minX === Infinity) return null
  return { x: minX, y: minY, width: maxX - minX, height: maxY - minY }
}

// cablePath is a cubic Bezier from an output pin to an input pin that
// leaves and enters horizontally, bowing wider for a cable that runs back.
export function cablePath(from: Point, to: Point): string {
  const dx = Math.max(56, Math.abs(to.x - from.x) * 0.5)
  return `M ${from.x} ${from.y} C ${from.x + dx} ${from.y}, ${to.x - dx} ${to.y}, ${to.x} ${to.y}`
}

/**
 * layoutGraph places nodes left to right in layers so every cable that is
 * not part of a loop points right. It breaks loops by dropping the DFS back
 * edges, ranks nodes by longest path, pulls a source up beside its nearest
 * consumer, orders each column by the barycenter of its neighbors, and sets
 * each node's height so its first cable runs straight where it can.
 */
export function layoutGraph(graph: FlowgraphGraph): Map<string, Point> {
  // Collect forward edges between distinct nodes, dropping loop back edges.
  const ids = graph.nodes.map((n) => n.id)
  const edges = forwardEdges(graph, ids)
  const succ = new Map<string, string[]>(ids.map((id) => [id, []]))
  const pred = new Map<string, string[]>(ids.map((id) => [id, []]))
  for (const e of edges) {
    succ.get(e.from)!.push(e.to)
    pred.get(e.to)!.push(e.from)
  }

  // Rank each node by its longest path from a source.
  const order = topoOrder(ids, succ, pred)
  const rank = new Map<string, number>()
  for (const id of order) {
    let r = 0
    for (const p of pred.get(id)!) r = Math.max(r, rank.get(p)! + 1)
    rank.set(id, r)
  }

  // Move each source right, next to its nearest consumer.
  for (const id of [...order].reverse()) {
    const outs = succ.get(id)!
    if (pred.get(id)!.length > 0 || outs.length === 0) continue
    rank.set(id, Math.min(...outs.map((o) => rank.get(o)!)) - 1)
  }

  // Order each column by the barycenter of its neighbors.
  const columns = orderColumns(order, rank, succ, pred)

  // Set each node's height from its upstream cables, then its downstream.
  return placeColumns(graph, columns, edges)
}

// LayoutEdge is a forward cable between two distinct nodes.
interface LayoutEdge {
  from: string
  to: string
  fromPort: string
  toPort: string
}

// forwardEdges lists cables between distinct nodes that do not close a loop
// in a depth-first walk from each node in ID order.
function forwardEdges(graph: FlowgraphGraph, ids: string[]): LayoutEdge[] {
  const out = new Map<string, LayoutEdge[]>(ids.map((id) => [id, []]))
  for (const c of graph.cables) {
    if (c.from.nodeId === c.to.nodeId) continue
    out.get(c.from.nodeId)?.push({
      from: c.from.nodeId,
      to: c.to.nodeId,
      fromPort: c.from.port,
      toPort: c.to.port,
    })
  }

  const state = new Map<string, 'open' | 'done'>()
  const kept: LayoutEdge[] = []
  const visit = (id: string) => {
    state.set(id, 'open')
    for (const e of out.get(id)!) {
      const s = state.get(e.to)
      if (s === 'open') continue
      kept.push(e)
      if (!s) visit(e.to)
    }
    state.set(id, 'done')
  }
  for (const id of ids) if (!state.has(id)) visit(id)
  return kept
}

// topoOrder sorts an acyclic graph, keeping ID order among ready nodes.
function topoOrder(
  ids: string[],
  succ: Map<string, string[]>,
  pred: Map<string, string[]>,
): string[] {
  const indegree = new Map(ids.map((id) => [id, pred.get(id)!.length]))
  const ready = ids.filter((id) => indegree.get(id) === 0)
  const order: string[] = []
  while (ready.length > 0) {
    const id = ready.shift()!
    order.push(id)
    for (const s of succ.get(id)!) {
      const d = indegree.get(s)! - 1
      indegree.set(s, d)
      if (d === 0) ready.push(s)
    }
  }
  return order
}

// orderColumns groups nodes by rank and sorts each column by the mean index
// of its neighbors in the column before it, then the column after it.
function orderColumns(
  order: string[],
  rank: Map<string, number>,
  succ: Map<string, string[]>,
  pred: Map<string, string[]>,
): string[][] {
  // Group nodes into columns in topological order.
  const width = Math.max(0, ...rank.values()) + 1
  const columns: string[][] = Array.from({ length: width }, () => [])
  for (const id of order) columns[rank.get(id)!]!.push(id)

  // Sweep right, then left, sorting by neighbor barycenter.
  const index = new Map<string, number>()
  const reindex = () =>
    columns.forEach((col) => col.forEach((id, i) => index.set(id, i)))
  reindex()
  for (let sweep = 0; sweep < ORDER_SWEEPS; sweep++) {
    const forward = sweep % 2 === 0
    const neighbors = forward ? pred : succ
    const cols = forward ? columns.slice(1) : columns.slice(0, -1).reverse()
    for (const col of cols) {
      const key = new Map(
        col.map((id) => {
          const ns = neighbors.get(id)!
          if (ns.length === 0) return [id, index.get(id)!]
          return [id, ns.reduce((s, n) => s + index.get(n)!, 0) / ns.length]
        }),
      )
      col.sort((a, b) => key.get(a)! - key.get(b)!)
      col.forEach((id, i) => index.set(id, i))
    }
  }
  return columns
}

// placeColumns sets x by column and y so each node's first upstream cable
// runs level, then lifts sources level with their first consumer, keeping
// NODE_GAP between stacked nodes.
function placeColumns(
  graph: FlowgraphGraph,
  columns: string[][],
  edges: LayoutEdge[],
): Map<string, Point> {
  const positions = new Map<string, Point>()
  const anchor = (id: string, port: string, side: 'in' | 'out') => {
    const node = graph.byId.get(id)!
    const ports = side === 'in' ? node.inputs : node.outputs
    return portOffsetY(
      node,
      Math.max(
        0,
        ports.findIndex((p) => p.name === port),
      ),
    )
  }

  // stack places a column's nodes top to bottom at their wanted heights.
  const stack = (
    col: string[],
    x: number,
    want: (id: string) => number | null,
  ) => {
    let bottom = -Infinity
    for (const id of col) {
      const w = want(id)
      const y = Math.max(w ?? bottom + NODE_GAP, bottom + NODE_GAP)
      const top = Number.isFinite(y) ? y : 0
      positions.set(id, { x, y: top })
      bottom = top + nodeHeight(graph.byId.get(id)!)
    }
  }

  // Place each column left to right from its upstream cables.
  columns.forEach((col, c) => {
    stack(col, c * (NODE_WIDTH + COLUMN_GAP), (id) => {
      const e = edges.find((e) => e.to === id && positions.has(e.from))
      if (!e) return null
      const src = positions.get(e.from)!
      return (
        src.y + anchor(e.from, e.fromPort, 'out') - anchor(id, e.toPort, 'in')
      )
    })
  })

  // Lift each column's sources level with their first consumer.
  columns.forEach((col, c) => {
    const hasSource = col.some((id) => !edges.some((e) => e.to === id))
    if (!hasSource) return
    stack(col, c * (NODE_WIDTH + COLUMN_GAP), (id) => {
      if (edges.some((e) => e.to === id)) return positions.get(id)?.y ?? null
      const e = edges.find((e) => e.from === id)
      if (!e) return null
      const dst = positions.get(e.to)!
      return (
        dst.y + anchor(e.to, e.toPort, 'in') - anchor(id, e.fromPort, 'out')
      )
    })
  })
  return positions
}
