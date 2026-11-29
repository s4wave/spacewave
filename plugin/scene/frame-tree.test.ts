import { describe, expect, it } from 'vitest'

import { SpatialFrame } from '@s4wave/sdk/scene/scene.pb.js'
import type { KeyedSet } from '@s4wave/sdk/world/entity-set.js'

import { composeFrames, type PlacedFrame } from './frame-tree.js'

// frame is a SpatialFrame at x, rotated a quarter turn about +Y when turn.
function frame(x: number, turn = false): SpatialFrame {
  const h = Math.SQRT1_2
  return SpatialFrame.create({
    transform: {
      position: { x, y: 0, z: 0 },
      orientation: turn ? { x: 0, y: h, z: 0, w: h } : undefined,
      scale: 1,
    },
  })
}

function set(rows: Record<string, PlacedFrame>): KeyedSet<PlacedFrame> {
  return {
    seqno: 1n,
    keys: Object.keys(rows),
    rows: new Map(Object.entries(rows)),
    complete: true,
  }
}

describe('composeFrames', () => {
  it('composes a chain and leaves frames past a broken link unplaced', () => {
    const poses = composeFrames(
      set({
        root: { frame: frame(100), objects: [] },
        a: { frame: frame(1, true), parent: 'root', objects: [] },
        b: {
          frame: frame(2),
          parent: 'a',
          objects: [{ key: 'cam', type: '' }],
        },
        lost: { parent: 'root', objects: [] },
        below: {
          frame: frame(1),
          parent: 'lost',
          objects: [{ key: 'dev', type: '' }],
        },
        c1: { frame: frame(1), parent: 'c2', objects: [] },
        c2: { frame: frame(1), parent: 'c1', objects: [] },
      }),
      'root',
    )
    // The root is the origin whatever its own transform says.
    expect(poses.get('root')?.elements[12]).toBe(0)
    // b sits 2 m along a's turned x axis, which is the root's -z.
    const b = poses.get('b')!.elements
    expect(b[12]).toBeCloseTo(1, 12)
    expect(b[14]).toBeCloseTo(-2, 12)
    expect(poses.get('lost')).toBeNull()
    expect(poses.get('below')).toBeNull()
    expect(poses.get('c1')).toBeNull()
    expect(poses.get('c2')).toBeNull()
  })

  it('moves a live frame and its children, composing only the keys asked', () => {
    const poses = composeFrames(
      set({
        root: { frame: frame(0), objects: [] },
        cam: { frame: frame(1), parent: 'root', objects: [] },
        lens: { frame: frame(0.5), parent: 'cam', objects: [] },
        still: { frame: frame(3), parent: 'root', objects: [] },
      }),
      'root',
      (key) =>
        key === 'cam'
          ? { position: { x: 4, y: 0, z: 0 }, scale: 1 }
          : undefined,
      ['lens'],
    )
    // The live pose moves cam and the lens it carries; still is not read.
    expect(poses.get('cam')?.elements[12]).toBe(4)
    expect(poses.get('lens')?.elements[12]).toBe(4.5)
    expect(poses.has('still')).toBe(false)
  })
})
