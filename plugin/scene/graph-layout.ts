import {
  forceCenter,
  forceLink,
  forceManyBody,
  forceSimulation,
  type SimulationNode,
} from 'd3-force-3d'

import type { KeyedSet } from '@s4wave/sdk/world/entity-set.js'

import type { GraphNode } from './graph-source.js'

// The graph layer's layout runs in a worker. The viewer gives each member
// and each edge between members a numeric slot, and tells the worker only
// what changed, by slot: the worker never sees an object key. Each tick the
// worker writes every slot's position into two buffers and transfers them:
// nodes holds x, y, z per node slot, and links holds both ends per link slot,
// in meters in the Scene's root frame. A free slot holds NaN, which draws
// nothing. The viewer copies the buffers into its geometry and returns them,
// so a settled layout allocates nothing.

// Point is a position in meters in the Scene's root frame.
export type Point = readonly [number, number, number]

// LayoutUpdate changes the layout's graph by slot. Links leave before the
// nodes they join, and every added link joins nodes that exist after the
// update.
export interface LayoutUpdate {
  readonly type: 'update'
  readonly nodeCapacity: number
  readonly linkCapacity: number
  readonly remove: readonly number[]
  readonly removeLinks: readonly number[]
  readonly add: readonly { slot: number; fixed: Point | null }[]
  readonly addLinks: readonly { slot: number; source: number; target: number }[]
  // fix holds a node at a point, or frees it to the layout when null.
  readonly fix: readonly { slot: number; at: Point | null }[]
}

// LayoutRequest is a message to the worker: a graph change, the start or end
// of a drag, which keeps the layout moving around the dragged node, or a
// tick's buffers handed back.
export type LayoutRequest =
  | LayoutUpdate
  | { readonly type: 'drag'; readonly active: boolean }
  | {
      readonly type: 'return'
      readonly nodes: Float32Array
      readonly links: Float32Array
    }

// LayoutTick is the worker's positions after a run of ticks. settled is true
// when the layout has stopped, and the worker ticks no more until the next
// request.
export interface LayoutTick {
  readonly type: 'tick'
  readonly nodes: Float32Array
  readonly links: Float32Array
  readonly settled: boolean
}

// metersPerUnit scales the force layout's units to meters, so a link spans
// about 0.6 m.
const metersPerUnit = 0.02

// reheat is the energy a change gives a layout that has settled.
const reheat = 0.3

interface LayoutNode extends SimulationNode {
  slot: number
}

interface LayoutLink {
  source: LayoutNode
  target: LayoutNode
}

// GraphLayout is the worker's force layout of the graph, by slot.
export class GraphLayout {
  private readonly nodes = new Map<number, LayoutNode>()
  private readonly links = new Map<number, LayoutLink>()
  private readonly linkForce = forceLink<LayoutNode>([]).distance(30)
  private readonly sim = forceSimulation<LayoutNode>([], 3)
    .force('charge', forceManyBody<LayoutNode>().strength(-30))
    .force('link', this.linkForce)
    .force('center', forceCenter<LayoutNode>())
    .stop()
  nodeCapacity = 0
  linkCapacity = 0

  // apply changes the graph and wakes the layout.
  apply(update: LayoutUpdate): void {
    // Apply removals and additions by validated numeric slot.
    for (const slot of update.removeLinks) this.links.delete(slot)
    for (const slot of update.remove) this.nodes.delete(slot)
    const added: LayoutNode[] = []
    for (const { slot, fixed } of update.add) {
      if (!isValidSlot(slot)) continue
      const node: LayoutNode = { slot }
      this.nodes.set(slot, node)
      if (fixed) fixNode(node, fixed)
      else added.push(node)
    }

    // Wire added links and apply pinned-position updates for existing nodes.
    for (const { slot, source, target } of update.addLinks) {
      if (!isValidSlot(slot)) continue
      const from = this.nodes.get(source)
      const to = this.nodes.get(target)
      if (from && to) this.links.set(slot, { source: from, target: to })
    }
    for (const { slot, at } of update.fix) {
      const node = this.nodes.get(slot)
      if (node) fixNode(node, at)
    }
    this.nodeCapacity = update.nodeCapacity
    this.linkCapacity = update.linkCapacity

    // Start a new node beside a placed neighbor, so a joining node does not
    // cross the graph; the simulation places the rest around the origin.
    if (added.length !== 0) {
      for (const link of this.links.values()) {
        startBeside(link.source, link.target)
        startBeside(link.target, link.source)
      }
    }

    // Refresh the force simulation with the live nodes and links, then reheat.
    this.sim.nodes([...this.nodes.values()])
    this.linkForce.links([...this.links.values()])
    this.sim.alpha(Math.max(this.sim.alpha(), reheat))
  }

  // drag keeps the layout moving while a node is dragged.
  drag(active: boolean): void {
    this.sim.alphaTarget(active ? reheat : 0)
    if (active) this.sim.alpha(Math.max(this.sim.alpha(), reheat))
  }

  // settled reports whether the layout has stopped.
  get settled(): boolean {
    return (
      this.sim.alphaTarget() === 0 && this.sim.alpha() < this.sim.alphaMin()
    )
  }

  // step runs one tick.
  step(): void {
    this.sim.tick()
  }

  // write writes each slot's position, in meters, into nodes and links,
  // which hold nodeCapacity and linkCapacity slots.
  write(nodes: Float32Array, links: Float32Array): void {
    for (let slot = 0; slot < this.nodeCapacity; slot++) {
      writePoint(nodes, slot * 3, this.nodes.get(slot))
    }
    for (let slot = 0; slot < this.linkCapacity; slot++) {
      const link = this.links.get(slot)
      writePoint(links, slot * 6, link?.source)
      writePoint(links, slot * 6 + 3, link?.target)
    }
  }
}

// isValidSlot reports whether slot is a non-negative integer index.
function isValidSlot(slot: number): boolean {
  return typeof slot === 'number' && Number.isInteger(slot) && slot >= 0
}

// fixNode holds node at a point in meters, or frees it when at is null.
function fixNode(node: LayoutNode, at: Point | null): void {
  if (!at) {
    node.fx = node.fy = node.fz = null
    return
  }
  node.x = node.fx = at[0] / metersPerUnit
  node.y = node.fy = at[1] / metersPerUnit
  node.z = node.fz = at[2] / metersPerUnit
}

// startBeside starts node near placed, unless node has a position.
function startBeside(node: LayoutNode, placed: LayoutNode): void {
  if (node.x !== undefined || placed.x === undefined) return
  node.x = placed.x + Math.random() - 0.5
  node.y = (placed.y ?? 0) + Math.random() - 0.5
  node.z = (placed.z ?? 0) + Math.random() - 0.5
}

// writePoint writes node's position in meters at i, or NaN with no node.
function writePoint(
  out: Float32Array,
  i: number,
  node: LayoutNode | undefined,
): void {
  if (!node || node.x === undefined) {
    out[i] = out[i + 1] = out[i + 2] = NaN
    return
  }
  out[i] = node.x * metersPerUnit
  out[i + 1] = (node.y ?? 0) * metersPerUnit
  out[i + 2] = (node.z ?? 0) * metersPerUnit
}

// SlotChange is what one sync changed: the update for the worker, and each
// node slot whose type changed, which recolors it.
export interface SlotChange {
  readonly update: LayoutUpdate
  readonly typed: readonly (readonly [number, string])[]
}

// minCapacity is the fewest slots a buffer holds; capacities double past it.
const minCapacity = 64

// GraphSlots keeps the viewer's slots for a graph layer's members and the
// edges between them. sync compares a watched set with the last one by row
// identity, since the watch keeps the row of a member it did not read
// again, and returns the changes by slot. A member's edges are kept whether
// or not their far end is a member, so a member that joins gains the edges
// to it without reading the others again.
export class GraphSlots {
  private readonly slotOf = new Map<string, number>()
  private readonly keyAt: (string | undefined)[] = []
  private readonly typeAt: string[] = []
  private readonly freeNodes: number[] = []
  private readonly rows = new Map<string, GraphNode | undefined>()
  // edges holds each member's edges, with each one's link slot or -1 while
  // its far end is not a member.
  private readonly edges = new Map<string, { target: string; slot: number }[]>()
  // sources holds, for each object an edge names, the members with an edge
  // to it.
  private readonly sources = new Map<string, Set<string>>()
  private readonly freeLinks: number[] = []
  private linkCount = 0
  private fixed = new Map<string, Point>()
  private change = emptyChange()
  nodeCapacity = 0
  linkCapacity = 0

  // key returns the member at slot.
  key(slot: number): string | undefined {
    return this.keyAt[slot]
  }

  // type returns the type of the member at slot.
  type(slot: number): string {
    return this.typeAt[slot] ?? ''
  }

  // slot returns the slot of member key.
  slot(key: string): number | undefined {
    return this.slotOf.get(key)
  }

  // sync moves the slots to set and fixed, the members held at a point, and
  // returns the change, or null when nothing changed.
  sync(
    set: KeyedSet<GraphNode>,
    fixed: ReadonlyMap<string, Point>,
  ): SlotChange | null {
    const members = new Set(set.keys)
    // A Map's iterator survives the deletion of the entry it is on.
    for (const key of this.slotOf.keys()) {
      if (!members.has(key)) this.removeNode(key)
    }
    for (const key of set.keys) {
      if (!this.slotOf.has(key)) this.addNode(key, fixed.get(key) ?? null)
      const row = set.rows.get(key)
      if (row !== this.rows.get(key) || !this.rows.has(key)) {
        this.setRow(key, row)
      }
    }
    for (const [key, at] of fixed) {
      const slot = this.slotOf.get(key)
      const was = this.fixed.get(key)
      if (slot !== undefined && !samePoint(was, at)) {
        this.change.fix.push({ slot, at })
      }
    }
    for (const key of this.fixed.keys()) {
      const slot = this.slotOf.get(key)
      if (slot !== undefined && !fixed.has(key)) {
        this.change.fix.push({ slot, at: null })
      }
    }
    this.fixed = new Map(fixed)

    const c = this.change
    this.change = emptyChange()
    if (
      c.remove.length +
        c.removeLinks.length +
        c.add.length +
        c.addLinks.length +
        c.fix.length +
        c.typed.length ===
      0
    ) {
      return null
    }
    this.nodeCapacity = capacity(this.keyAt.length)
    this.linkCapacity = capacity(this.linkCount)
    return {
      update: {
        type: 'update',
        nodeCapacity: this.nodeCapacity,
        linkCapacity: this.linkCapacity,
        remove: c.remove,
        removeLinks: c.removeLinks,
        add: c.add,
        addLinks: c.addLinks,
        fix: c.fix,
      },
      typed: c.typed,
    }
  }

  private addNode(key: string, fixed: Point | null): void {
    const slot = this.freeNodes.pop() ?? this.keyAt.length
    this.slotOf.set(key, slot)
    this.keyAt[slot] = key
    this.typeAt[slot] = ''
    this.change.add.push({ slot, fixed })
    // Join the members' edges to the new member.
    for (const source of this.sources.get(key) ?? []) {
      for (const edge of this.edges.get(source) ?? []) {
        if (edge.target === key && edge.slot < 0) this.link(source, edge)
      }
    }
  }

  private removeNode(key: string): void {
    this.setRow(key, undefined)
    this.rows.delete(key)
    for (const source of this.sources.get(key) ?? []) {
      for (const edge of this.edges.get(source) ?? []) {
        if (edge.target === key) this.unlink(edge)
      }
    }
    const slot = this.slotOf.get(key)!
    this.slotOf.delete(key)
    this.keyAt[slot] = undefined
    this.typeAt[slot] = ''
    this.freeNodes.push(slot)
    this.change.remove.push(slot)
  }

  // setRow replaces member key's edges with row's.
  private setRow(key: string, row: GraphNode | undefined): void {
    for (const edge of this.edges.get(key) ?? []) {
      this.unlink(edge)
      this.sources.get(edge.target)?.delete(key)
    }
    this.edges.delete(key)
    this.rows.set(key, row)
    const slot = this.slotOf.get(key)!
    const type = row?.type ?? ''
    if (type !== this.typeAt[slot]) {
      this.typeAt[slot] = type
      this.change.typed.push([slot, type])
    }
    if (!row) return
    const edges: { target: string; slot: number }[] = []
    for (const { target } of row.edges) {
      if (target === key) continue
      const edge = { target, slot: -1 }
      edges.push(edge)
      let set = this.sources.get(target)
      if (!set) this.sources.set(target, (set = new Set()))
      set.add(key)
      if (this.slotOf.has(target)) this.link(key, edge)
    }
    this.edges.set(key, edges)
  }

  private link(source: string, edge: { target: string; slot: number }): void {
    edge.slot = this.freeLinks.pop() ?? this.linkCount++
    this.change.addLinks.push({
      slot: edge.slot,
      source: this.slotOf.get(source)!,
      target: this.slotOf.get(edge.target)!,
    })
  }

  private unlink(edge: { slot: number }): void {
    if (edge.slot < 0) return
    this.freeLinks.push(edge.slot)
    this.change.removeLinks.push(edge.slot)
    edge.slot = -1
  }
}

function emptyChange() {
  return {
    remove: [] as number[],
    removeLinks: [] as number[],
    add: [] as { slot: number; fixed: Point | null }[],
    addLinks: [] as { slot: number; source: number; target: number }[],
    fix: [] as { slot: number; at: Point | null }[],
    typed: [] as (readonly [number, string])[],
  }
}

// capacity is the buffer slots for n used slots: a power of two, so the
// buffers grow by doubling.
function capacity(n: number): number {
  let c = minCapacity
  while (c < n) c *= 2
  return c
}

// samePoint reports whether two points are equal.
export function samePoint(a: Point | undefined, b: Point | undefined): boolean {
  return (
    a === b || (!!a && !!b && a[0] === b[0] && a[1] === b[1] && a[2] === b[2])
  )
}
