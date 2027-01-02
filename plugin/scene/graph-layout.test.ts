import { describe, expect, it } from 'vitest'

import type { KeyedSet } from '@s4wave/sdk/world/entity-set.js'

import { GraphLayout, GraphSlots, type Point } from './graph-layout.js'
import type { GraphNode } from './graph-source.js'

function node(type: string, ...targets: string[]): GraphNode {
  return {
    type,
    edges: targets.map((target) => ({ predicate: '<p>', target })),
    truncated: false,
  }
}

function set(rows: Map<string, GraphNode>): KeyedSet<GraphNode> {
  return { seqno: 1n, keys: [...rows.keys()], rows, complete: true }
}

const none = new Map<string, Point>()

describe('GraphSlots', () => {
  it('links members only, joins a late member, and reuses freed slots', () => {
    const slots = new GraphSlots()
    const a = node('flowgraph', 'dev/1', 'outside')
    const rows = new Map([['fg/a', a]])

    // A member's edge to an object outside the layer draws no link.
    const first = slots.sync(set(rows), none)!
    expect(first.update.add).toEqual([{ slot: 0, fixed: null }])
    expect(first.update.addLinks).toEqual([])
    expect(first.typed).toEqual([[0, 'flowgraph']])

    // A Device that joins gains the edge to it without fg/a being read
    // again: its row keeps its identity.
    rows.set('dev/1', node('spacewave/device'))
    const joined = slots.sync(set(rows), none)!
    expect(joined.update.add).toEqual([{ slot: 1, fixed: null }])
    expect(joined.update.addLinks).toEqual([{ slot: 0, source: 0, target: 1 }])

    // An unchanged set changes nothing.
    expect(slots.sync(set(rows), none)).toBeNull()

    // A member that leaves frees its slot and its links, and the next member
    // takes them.
    rows.delete('dev/1')
    const left = slots.sync(set(rows), none)!
    expect(left.update.remove).toEqual([1])
    expect(left.update.removeLinks).toEqual([0])
    rows.set('fg/b', node('flowgraph', 'fg/a'))
    const reused = slots.sync(set(rows), none)!
    expect(reused.update.add).toEqual([{ slot: 1, fixed: null }])
    expect(reused.update.addLinks).toEqual([{ slot: 0, source: 1, target: 0 }])
    expect(slots.key(1)).toBe('fg/b')
  })

  it('fixes a pinned member and frees it when the pin goes', () => {
    const slots = new GraphSlots()
    const rows = new Map([['fg/a', node('flowgraph')]])
    const at: Point = [1, 2, 3]
    const pinned = slots.sync(set(rows), new Map([['fg/a', at]]))!
    expect(pinned.update.add).toEqual([{ slot: 0, fixed: at }])
    expect(slots.sync(set(rows), new Map([['fg/a', [1, 2, 3]]]))).toBeNull()
    const freed = slots.sync(set(rows), none)!
    expect(freed.update.fix).toEqual([{ slot: 0, at: null }])
  })
})

describe('GraphLayout', () => {
  it('places linked nodes, holds a fixed one, and settles', () => {
    const layout = new GraphLayout()
    layout.apply({
      type: 'update',
      nodeCapacity: 4,
      linkCapacity: 2,
      remove: [],
      removeLinks: [],
      add: [
        { slot: 0, fixed: null },
        { slot: 1, fixed: null },
        { slot: 2, fixed: [1, 2, 3] },
      ],
      addLinks: [
        { slot: 0, source: 0, target: 1 },
        { slot: 1, source: 1, target: 2 },
      ],
      fix: [],
    })
    let ticks = 0
    while (!layout.settled && ticks < 1000) {
      layout.step()
      ticks++
    }
    expect(layout.settled).toBe(true)
    const nodes = new Float32Array(4 * 3)
    const links = new Float32Array(2 * 6)
    layout.write(nodes, links)
    for (let i = 0; i < 9; i++) expect(Number.isFinite(nodes[i])).toBe(true)
    expect([...nodes.subarray(6, 9)]).toEqual([1, 2, 3])
    // The free slot draws nothing.
    expect(nodes.subarray(9).every(Number.isNaN)).toBe(true)
    // Each link's ends are its nodes' positions.
    expect([...links.subarray(0, 3)]).toEqual([...nodes.subarray(0, 3)])
    expect([...links.subarray(9, 12)]).toEqual([1, 2, 3])
  })

  it('ignores non-integer and prototype-key slots without polluting prototypes', () => {
    const layout = new GraphLayout()
    const protoSlot = '__proto__' as unknown as number
    const ctorSlot = 'constructor' as unknown as number

    // Apply updates carrying prototype-like keys in every slot field.
    layout.apply({
      type: 'update',
      nodeCapacity: 2,
      linkCapacity: 1,
      remove: [protoSlot],
      removeLinks: [protoSlot],
      add: [
        { slot: 0, fixed: [1, 2, 3] },
        { slot: protoSlot, fixed: [9, 9, 9] },
      ],
      addLinks: [{ slot: protoSlot, source: 0, target: protoSlot }],
      fix: [
        { slot: protoSlot, at: [4, 5, 6] },
        { slot: ctorSlot, at: null },
      ],
    })

    // Prototypes remain untouched while valid slot 0 still writes normally.
    expect('fx' in Object.prototype).toBe(false)
    expect('fx' in Array.prototype).toBe(false)
    expect('x' in Array.prototype).toBe(false)
    const nodes = new Float32Array(2 * 3)
    const links = new Float32Array(1 * 6)
    layout.write(nodes, links)
    expect([...nodes.subarray(0, 3)]).toEqual([1, 2, 3])
    expect(nodes.subarray(3).every(Number.isNaN)).toBe(true)
  })
})
