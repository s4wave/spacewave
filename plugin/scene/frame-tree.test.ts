import { Vector3 } from 'three'
import { describe, expect, it } from 'vitest'

import { SpatialFrame } from '@s4wave/sdk/scene/scene.pb.js'
import type { KeyedSet } from '@s4wave/sdk/world/entity-set.js'

import { composeFrames, type PlacedFrame } from './frame-tree.js'
import { anchorMatrix } from './geodetic.js'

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

describe('anchorMatrix', () => {
  it('places a frame under an anchored root on the Earth to a millimetre', () => {
    const lat = 37.7749
    const lon = -122.4194
    const h = 12.5
    // b sits 50 m up and 100 m along the root's -Z, which heading 90 points
    // east.
    const child = SpatialFrame.create({
      transform: { position: { x: 0, y: 50, z: -100 }, scale: 1 },
    })
    const poses = composeFrames(
      set({
        root: { frame: frame(0), objects: [] },
        b: { frame: child, parent: 'root', objects: [] },
      }),
      'root',
    )
    const at = (heading: number) =>
      new Vector3().applyMatrix4(
        anchorMatrix({ latitude: lat, longitude: lon, height: h, heading })
          .clone()
          .multiply(poses.get('b')!),
      )

    // The expected point is the anchor's ECEF position, from the WGS84
    // radii, plus the offsets along the local east, north and up vectors.
    const a = 6378137
    const e2 = 6.69437999014e-3
    const phi = (lat * Math.PI) / 180
    const lam = (lon * Math.PI) / 180
    const n = a / Math.sqrt(1 - e2 * Math.sin(phi) ** 2)
    const origin = new Vector3(
      (n + h) * Math.cos(phi) * Math.cos(lam),
      (n + h) * Math.cos(phi) * Math.sin(lam),
      (n * (1 - e2) + h) * Math.sin(phi),
    )
    const east = new Vector3(-Math.sin(lam), Math.cos(lam), 0)
    const north = new Vector3(
      -Math.sin(phi) * Math.cos(lam),
      -Math.sin(phi) * Math.sin(lam),
      Math.cos(phi),
    )
    const up = new Vector3(
      Math.cos(phi) * Math.cos(lam),
      Math.cos(phi) * Math.sin(lam),
      Math.sin(phi),
    )
    const want = (along: Vector3) =>
      origin.clone().addScaledVector(along, 100).addScaledVector(up, 50)
    expect(at(90).distanceTo(want(east))).toBeLessThan(1e-3)
    expect(at(0).distanceTo(want(north))).toBeLessThan(1e-3)
    expect(at(180).distanceTo(want(north.clone().negate()))).toBeLessThan(1e-3)
  })
})
