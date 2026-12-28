import { Matrix4, PerspectiveCamera } from 'three'
import { describe, expect, it } from 'vitest'

import { ChunkEncoding } from '@s4wave/core/timeseries/timeseries.pb.js'
import { ObservationStatus } from '@s4wave/sdk/scene/posetrack/posetrack.pb.js'
import type { WatchSegmentsResponse } from '@s4wave/sdk/timeseries/timeseries.pb.js'
import type { KeyedSet } from '@s4wave/sdk/world/entity-set.js'

import type { PlacedFrame } from './frame-tree.js'
import {
  buildComparisonMarkers,
  comparePosesAt,
  formatPoseComparison,
} from './pose-compare.js'
import { SceneHistory } from './pose-history.js'
import { MarkerLayer } from './marker-layer.js'

// fittedChunk encodes knots in the swinging-door wire format for tests.
function fittedChunk(
  quantum: number,
  minTime: number,
  knots: [number, number][],
) {
  const out: number[] = []
  const head = new DataView(new ArrayBuffer(8))
  head.setFloat64(0, quantum, true)
  out.push(...new Uint8Array(head.buffer))
  const uvarint = (n: number) => {
    while (n >= 0x80) {
      out.push((n & 0x7f) | 0x80)
      n = Math.floor(n / 128)
    }
    out.push(n)
  }
  let prevT = minTime
  let prevQ = 0
  for (const [t, v] of knots) {
    uvarint(t - prevT)
    prevT = t
    if (Number.isNaN(v)) uvarint(1)
    else {
      const q = Math.round(v / quantum)
      const d = q - prevQ
      prevQ = q
      uvarint((d >= 0 ? d * 2 : -d * 2 - 1) * 2)
    }
  }
  return {
    minTime: BigInt(minTime),
    maxTime: BigInt(prevT),
    encoding: ChunkEncoding.FITTED,
    data: new Uint8Array(out),
  }
}

// buildMultiSourceWatch builds one WatchSegmentsResponse with two competing
// trackers (one calibrated with confidence, one uncalibrated without
// confidence) and one separate linked estimate.
function buildMultiSourceWatch(): WatchSegmentsResponse {
  let id = 0n
  const series: NonNullable<WatchSegmentsResponse['series']> = []
  const segSeries: {
    series: bigint
    chunks: ReturnType<typeof fittedChunk>[]
  }[] = []

  const addStream = (
    labels: Record<string, string>,
    t: number,
    pos: [number, number, number],
    confidence?: number,
  ) => {
    const comps: [string, number][] = [
      ['x', pos[0]],
      ['y', pos[1]],
      ['z', pos[2]],
      ['qx', 0],
      ['qy', 0],
      ['qz', 0],
      ['qw', 1],
    ]
    if (confidence !== undefined) comps.push(['confidence', confidence])
    for (const [comp, val] of comps) {
      const s = id++
      const allLabels = Object.entries({ ...labels, component: comp })
        .sort(([a], [b]) => a.localeCompare(b))
        .map(([name, value]) => ({ name, value }))
      series.push({ series: s, labels: { labels: allLabels } })
      segSeries.push({
        series: s,
        chunks: [fittedChunk(0.0001, t, [[t, val]])],
      })
    }
  }

  addStream(
    {
      frame: 'frame/rover',
      source: 'tracker/camera',
      calibration_rev: 'cal-1',
    },
    1000,
    [3.6, 0, 0],
    0.9,
  )
  addStream(
    { frame: 'frame/rover', source: 'tracker/odom' },
    1200,
    [4.2, 0.8, 0],
  )
  addStream(
    {
      frame: 'frame/rover',
      source: 'estimate/fused',
      kind: 'estimate',
      rule: 'confidence-weighted',
      inputs: 'tracker/camera,tracker/odom',
      flowgraph: 'flowgraph/lab',
      node: 'fuse-1',
    },
    1200,
    [3.8, 0.2, 0],
    0.85,
  )
  return {
    series,
    segments: [{ series: segSeries }],
    through: 1500n,
  }
}

describe('pose comparison at pinned time', () => {
  it('reconstructs multi-source history, linked estimate, distance apart and missing calibration identically to Go', () => {
    const history = new SceneHistory()
    history.apply('rec', buildMultiSourceWatch())

    const pinnedAtMs = 1500
    const observations = history.observationsAt('frame/rover', pinnedAtMs)
    const estimates = history.estimatesAt('frame/rover', pinnedAtMs)
    const comparison = comparePosesAt(
      'frame/rover',
      pinnedAtMs,
      observations,
      estimates,
      1000,
    )

    expect(comparison.missingCalibration).toBe(true)
    expect(comparison.observations).toHaveLength(2)
    expect(comparison.observations?.[0]?.source).toBe('tracker/camera')
    expect(comparison.observations?.[0]?.ageMs).toBe(500n)
    expect(comparison.observations?.[0]?.confidence).toBeCloseTo(0.9, 3)
    expect(comparison.observations?.[0]?.calibrationRev).toBe('cal-1')
    expect(comparison.observations?.[0]?.missingCalibration).toBe(false)
    expect(comparison.observations?.[0]?.status).toBe(
      ObservationStatus.OBSERVED,
    )

    expect(comparison.observations?.[1]?.source).toBe('tracker/odom')
    expect(comparison.observations?.[1]?.ageMs).toBe(300n)
    expect(comparison.observations?.[1]?.confidence).toBeUndefined()
    expect(comparison.observations?.[1]?.missingCalibration).toBe(true)

    expect(comparison.disagreements).toHaveLength(1)
    expect(comparison.disagreements?.[0]?.distanceMeters).toBeCloseTo(1.0, 3)
    expect(comparison.disagreements?.[0]?.missingCalibration).toBe(true)
    expect(comparison.disagreements?.[0]?.missingCalibrationSources).toEqual([
      'tracker/odom',
    ])

    expect(comparison.estimates).toHaveLength(1)
    expect(comparison.estimates?.[0]?.source).toBe('estimate/fused')
    expect(comparison.estimates?.[0]?.missingCalibration).toBe(true)
    expect(comparison.estimates?.[0]?.inputs?.map((i) => i.source)).toEqual([
      'tracker/camera',
      'tracker/odom',
    ])

    const text = formatPoseComparison(comparison)
    expect(text).toContain('Frame: frame/rover')
    expect(text).toContain('Warning: missing calibration on tracker/odom')
    expect(text).toContain(
      'tracker/camera: pos (3.600, 0.000, 0.000) m | age 500 ms | confidence 0.90 | calibration cal-1 | observed',
    )
    expect(text).toContain(
      'tracker/odom: pos (4.200, 0.800, 0.000) m | age 300 ms | confidence none | calibration missing | observed',
    )
    expect(text).toContain(
      'tracker/camera <-> tracker/odom: 1.000 m (uncalibrated: tracker/odom)',
    )
    expect(text).toContain(
      'estimate/fused [confidence-weighted]: pos (3.800, 0.200, 0.000) m | age 300 ms | confidence 0.85 | inputs: tracker/camera, tracker/odom | missing input calibration | observed',
    )
  })

  it('marks readings older than stale threshold stale while keeping last known position and age', () => {
    const history = new SceneHistory()
    history.apply('rec', buildMultiSourceWatch())

    const pinnedAtMs = 3000
    const comparison = comparePosesAt(
      'frame/rover',
      pinnedAtMs,
      history.observationsAt('frame/rover', pinnedAtMs),
      history.estimatesAt('frame/rover', pinnedAtMs),
      1000,
    )

    expect(comparison.observations?.[0]?.status).toBe(ObservationStatus.STALE)
    expect(comparison.observations?.[0]?.ageMs).toBe(2000n)
    expect(comparison.observations?.[0]?.transform?.position?.x).toBeCloseTo(
      3.6,
      3,
    )
    expect(formatPoseComparison(comparison)).toContain('age 2.0 s')
  })
})

describe('comparison markers and fitted continuity', () => {
  it('keeps competing comparison markers at distinct world positions after MarkerLayer.move and during gaps', () => {
    // Build a frame tree with a moving parent and one tracked child object.
    const set: KeyedSet<PlacedFrame> = {
      seqno: 1n,
      complete: true,
      keys: ['scene/root', 'frame/parent', 'frame/rover'],
      rows: new Map<string, PlacedFrame>([
        [
          'scene/root',
          {
            frame: { transform: { position: { x: 0, y: 0, z: 0 }, scale: 1 } },
            objects: [],
          },
        ],
        [
          'frame/parent',
          {
            parent: 'scene/root',
            frame: { transform: { position: { x: 10, y: 0, z: 0 }, scale: 1 } },
            objects: [],
          },
        ],
        [
          'frame/rover',
          {
            parent: 'frame/parent',
            frame: { transform: { position: { x: 0, y: 0, z: 0 }, scale: 1 } },
            objects: [{ key: 'device/rover', type: 'device' }],
          },
        ],
      ]),
    }

    // Build comparison with two competing sources and one separate estimate.
    const comparison = comparePosesAt(
      'frame/rover',
      1500,
      [
        {
          source: 'tracker/camera',
          transform: { position: { x: 3.6, y: 0, z: 0 }, scale: 1 },
          observedAt: 1000,
          confidence: 0.9,
          calibrationRev: 'cal-1',
        },
        {
          source: 'tracker/odom',
          transform: { position: { x: 4.2, y: 0.8, z: 0 }, scale: 1 },
          observedAt: 1200,
          calibrationRev: '',
        },
      ],
      [
        {
          source: 'estimate/fused',
          transform: { position: { x: 3.8, y: 0.2, z: 0 }, scale: 1 },
          observedAt: 1200,
          confidence: 0.85,
          rule: 'confidence-weighted',
          flowgraphKey: 'flowgraph/lab',
          nodeId: 'fuse-1',
          inputs: [
            {
              frameKey: 'frame/rover',
              source: 'tracker/camera',
              calibrationRev: 'cal-1',
            },
            { frameKey: 'frame/rover', source: 'tracker/odom' },
          ],
        },
      ],
      1000,
    )

    // Evaluate parent via a scrubbed historical transform placing parent at x=100.
    const compMarkers = buildComparisonMarkers(
      set,
      'scene/root',
      (key) =>
        key === 'frame/parent'
          ? { position: { x: 100, y: 0, z: 0 }, scale: 1 }
          : undefined,
      comparison,
    )
    expect(compMarkers).toHaveLength(3)

    // Sync primary + comparison markers into MarkerLayer, then apply live moves
    // and a gap (null) for frame/rover.
    const primaryMarker = {
      id: 'frame/rover device/rover',
      frameKey: 'frame/rover',
      objectKey: 'device/rover',
      objectType: 'device',
      matrix: new Matrix4().makeTranslation(103.6, 0, 0),
      shape: { kind: 'dot' as const },
      live: 'live' as const,
    }
    const layer = new MarkerLayer()
    layer.sync([primaryMarker, ...compMarkers])
    layer.move(
      new Map([['frame/rover', new Matrix4().makeTranslation(999, 0, 0)]]),
    )
    layer.group.updateMatrixWorld(true)

    const camera = new PerspectiveCamera()
    const probed = new Map(layer.probe(camera).map((m) => [m.id, m.world]))
    expect(probed.get('frame/rover device/rover')?.[0]).toBeCloseTo(999, 3)
    expect(probed.get('frame/rover source:tracker/camera')?.[0]).toBeCloseTo(
      103.6,
      3,
    )
    expect(probed.get('frame/rover source:tracker/odom')?.[0]).toBeCloseTo(
      104.2,
      3,
    )
    expect(probed.get('frame/rover source:tracker/odom')?.[1]).toBeCloseTo(
      0.8,
      3,
    )
    expect(probed.get('frame/rover estimate:estimate/fused')?.[0]).toBeCloseTo(
      103.8,
      3,
    )

    // During a gap, the primary marker hides while comparison markers stay visible.
    layer.move(new Map([['frame/rover', null]]))
    const visibleById = new Map(
      layer.group.children.map((child) => [child.name, child.visible]),
    )
    expect(visibleById.get('frame/rover device/rover')).toBe(false)
    expect(visibleById.get('frame/rover source:tracker/camera')).toBe(true)
    expect(visibleById.get('frame/rover source:tracker/odom')).toBe(true)
    expect(visibleById.get('frame/rover estimate:estimate/fused')).toBe(true)
    layer.dispose()
  })

  it('keeps continuous fitted streams spanning >1000 ms observed with age 0 ms and preserves confidence across outage gaps', () => {
    const history = new SceneHistory()
    const comps: [string, [number, number][]][] = [
      [
        'x',
        [
          [1000, 1.0],
          [4000, 4.0],
          [4001, Number.NaN],
        ],
      ],
      [
        'y',
        [
          [1000, 0],
          [4000, 0],
          [4001, Number.NaN],
        ],
      ],
      [
        'z',
        [
          [1000, 0],
          [4000, 0],
          [4001, Number.NaN],
        ],
      ],
      [
        'qx',
        [
          [1000, 0],
          [4000, 0],
          [4001, Number.NaN],
        ],
      ],
      [
        'qy',
        [
          [1000, 0],
          [4000, 0],
          [4001, Number.NaN],
        ],
      ],
      [
        'qz',
        [
          [1000, 0],
          [4000, 0],
          [4001, Number.NaN],
        ],
      ],
      [
        'qw',
        [
          [1000, 1],
          [4000, 1],
          [4001, Number.NaN],
        ],
      ],
      [
        'confidence',
        [
          [1000, 0.8],
          [4000, 0.8],
          [4001, Number.NaN],
        ],
      ],
    ]
    history.apply('rec', {
      series: comps.map(([comp], i) => ({
        series: BigInt(i),
        labels: {
          labels: [
            { name: 'calibration_rev', value: 'cal-1' },
            { name: 'component', value: comp },
            { name: 'frame', value: 'frame/rover' },
            { name: 'source', value: 'tracker/linear' },
          ],
        },
      })),
      segments: [
        {
          series: comps.map(([, knots], i) => ({
            series: BigInt(i),
            chunks: [fittedChunk(0.0001, 1000, knots)],
          })),
        },
      ],
      through: 5000n,
    })

    // Inside the continuous fitted span (>1000 ms after knot at 1000), age is 0 ms and status is OBSERVED.
    const activeCmp = comparePosesAt(
      'frame/rover',
      2500,
      history.observationsAt('frame/rover', 2500),
      [],
      1000,
    )
    expect(activeCmp.observations?.[0]?.status).toBe(ObservationStatus.OBSERVED)
    expect(activeCmp.observations?.[0]?.ageMs).toBe(0n)
    expect(activeCmp.observations?.[0]?.transform?.position?.x).toBeCloseTo(
      2.5,
      3,
    )
    expect(activeCmp.observations?.[0]?.confidence).toBeCloseTo(0.8, 3)

    // After the stream-wide outage gap at 4001, status is STALE with age 1000 ms and last-known confidence preserved.
    const gapCmp = comparePosesAt(
      'frame/rover',
      5000,
      history.observationsAt('frame/rover', 5000),
      [],
      1000,
    )
    expect(gapCmp.observations?.[0]?.status).toBe(ObservationStatus.STALE)
    expect(gapCmp.observations?.[0]?.ageMs).toBe(1000n)
    expect(gapCmp.observations?.[0]?.transform?.position?.x).toBeCloseTo(4.0, 3)
    expect(gapCmp.observations?.[0]?.confidence).toBeCloseTo(0.8, 3)
  })
})
