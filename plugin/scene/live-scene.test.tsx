// @vitest-environment happy-dom
import { cleanup, fireEvent, render, screen } from '@testing-library/react'
import { PerspectiveCamera } from 'three'
import { afterEach, describe, expect, it, vi } from 'vitest'

import { ChunkEncoding } from '@s4wave/core/timeseries/timeseries.pb.js'
import { CameraTypeID } from '@s4wave/sdk/camera/camera_typeid.pb.js'
import { DeviceAvailabilityState } from '@s4wave/sdk/device/device.pb.js'
import { DeviceTypeID } from '@s4wave/sdk/device/device_typeid.pb.js'
import type { NodeTrackEvent } from '@s4wave/sdk/flowgraph/flowgraph.pb.js'
import {
  ObservationStatus,
  Poses,
} from '@s4wave/sdk/scene/posetrack/posetrack.pb.js'
import type { WatchSegmentsResponse } from '@s4wave/sdk/timeseries/timeseries.pb.js'
import type { KeyedSet } from '@s4wave/sdk/world/entity-set.js'

import { ComparePanel } from './ComparePanel.js'
import type { PlacedFrame } from './frame-tree.js'
import { LivePoses, trackKey, type TrackEvent } from './live-poses.js'
import { MarkerLayer } from './marker-layer.js'
import { formatPoseComparison } from './pose-compare.js'
import { SceneHistory } from './pose-history.js'
import { SceneClock } from './scene-clock.js'
import { initialLayer, reduceLayer } from './scene-viewer-state.js'
import { buildSceneComparison, placedNotes, placedView } from './placed-view.js'
import { PlacedList } from './SceneViewer.js'
import { splatChoices, splatURL, UnixFSSplatPlugin } from './splat-source.js'
import { TimeBar } from './TimeBar.js'

// fittedChunk encodes swinging-door knots for recorded pose history tests.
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
    if (Number.isNaN(v)) {
      uvarint(1)
      continue
    }
    const q = Math.round(v / quantum)
    const d = q - prevQ
    prevQ = q
    uvarint((d >= 0 ? d * 2 : -d * 2 - 1) * 2)
  }
  return {
    encoding: ChunkEncoding.FITTED,
    minTime: BigInt(minTime),
    maxTime: BigInt(prevT),
    data: new Uint8Array(out),
  }
}

// buildRecordedHistory constructs a TimeSeries watch response for frameKey
// with recorded positions at t=1000..2000, a recording gap at t=2400..2800,
// and a resumption at t=3000.
function buildRecordedHistory(
  frameKey: string,
  source: string,
): WatchSegmentsResponse {
  const names = ['x', 'y', 'z', 'qx', 'qy', 'qz', 'qw'] as const
  const knotsByComp: Record<(typeof names)[number], [number, number][]> = {
    x: [
      [1000, 0.25],
      [2000, 0.5],
      [2400, Number.NaN],
      [3000, 1.25],
    ],
    y: [
      [1000, 0.1],
      [2000, 0.2],
      [2400, Number.NaN],
      [3000, 0.5],
    ],
    z: [
      [1000, 0.0],
      [2000, 0.0],
      [2400, Number.NaN],
      [3000, -0.75],
    ],
    qx: [
      [1000, 0],
      [2000, 0],
      [2400, Number.NaN],
      [3000, 0],
    ],
    qy: [
      [1000, 0],
      [2000, 0],
      [2400, Number.NaN],
      [3000, 0],
    ],
    qz: [
      [1000, 0],
      [2000, 0],
      [2400, Number.NaN],
      [3000, 0],
    ],
    qw: [
      [1000, 1],
      [2000, 1],
      [2400, Number.NaN],
      [3000, 1],
    ],
  }
  return {
    series: names.map((component, i) => ({
      series: BigInt(i),
      labels: {
        labels: [
          { name: 'calibration_rev', value: 'cal-v1' },
          { name: 'component', value: component },
          { name: 'frame', value: frameKey },
          { name: 'source', value: source },
        ],
      },
    })),
    segments: [
      {
        series: names.map((component, i) => ({
          series: BigInt(i),
          chunks: [fittedChunk(0.0001, 1000, knotsByComp[component])],
        })),
      },
    ],
    through: 3500n,
  }
}

// buildMinimalSplatGLB builds a minimal binary glTF 2.0 payload matching the
// KHR_gaussian_splatting layout produced by sdk/scene/capture.
function buildMinimalSplatGLB(): Uint8Array {
  const jsonText = JSON.stringify({
    asset: { version: '2.0' },
    extensionsUsed: ['KHR_gaussian_splatting'],
    extensionsRequired: ['KHR_gaussian_splatting'],
    meshes: [
      {
        primitives: [
          {
            mode: 0,
            attributes: {
              POSITION: 0,
              'KHR_gaussian_splatting:ROTATION': 1,
              'KHR_gaussian_splatting:SCALE': 2,
              'KHR_gaussian_splatting:OPACITY': 3,
              'KHR_gaussian_splatting:SH_DEGREE_0_COEF_0': 4,
            },
            extensions: {
              KHR_gaussian_splatting: {
                kernel: 'ellipse',
                projection: 'perspective',
                sortingMethod: 'cameraDistance',
                colorSpace: 'srgb_rec709_display',
              },
            },
          },
        ],
      },
    ],
  })
  const padded = jsonText + ' '.repeat((4 - (jsonText.length % 4)) % 4)
  const jsonBytes = new TextEncoder().encode(padded)
  const totalLen = 12 + 8 + jsonBytes.byteLength
  const out = new Uint8Array(totalLen)
  const view = new DataView(out.buffer)
  out.set(new TextEncoder().encode('glTF'), 0)
  view.setUint32(4, 2, true)
  view.setUint32(8, totalLen, true)
  view.setUint32(12, jsonBytes.byteLength, true)
  out.set(new TextEncoder().encode('JSON'), 16)
  out.set(jsonBytes, 20)
  return out
}

// poseUnit creates a live pose WatchNodeTrackEvent for frameKey.
function poseUnit(
  frameKey: string,
  source: string,
  capturedAtMs: number,
  pos: [number, number, number],
  keyframe = true,
): TrackEvent {
  const data = Poses.toBinary({
    poses: [
      {
        frameKey,
        source,
        transform: {
          position: { x: pos[0], y: pos[1], z: pos[2] },
          scale: 1,
        },
        capturedAt: new Date(capturedAtMs),
        confidence: 0.94,
        calibrationRev: 'cal-v1',
      },
    ],
  })
  const event: NodeTrackEvent = {
    state: { case: 'unit', value: { frame: { keyframe, data } } },
  }
  return { kind: 'watch', event }
}

afterEach(() => {
  cleanup()
  vi.useRealTimers()
})

describe('live Scene viewer with recorded data and stopped-feed honesty', () => {
  it('loads a scan, opens two Scenes with sensor and actuator in one frame, stops the feed, scrubs and returns to live', async () => {
    // 1. Load a 3D Tiles Gaussian splat scan through UnixFSSplatPlugin and the
    // Scene splat layer reducer.
    const scanFiles: Record<string, Uint8Array> = {
      'tileset.json': new TextEncoder().encode(
        JSON.stringify({
          asset: { version: '1.1' },
          geometricError: 6.0,
          root: {
            boundingVolume: { box: [0, 1.2, 0, 2, 0, 0, 0, 1.2, 0, 0, 0, 2] },
            geometricError: 0,
            refine: 'REPLACE',
            content: { uri: 'tiles/0.glb' },
          },
        }),
      ),
      'tiles/0.glb': buildMinimalSplatGLB(),
    }
    expect(splatChoices(['/tileset.json', '/tiles/0.glb'])).toEqual([
      '/tileset.json',
    ])
    const plugin = new UnixFSSplatPlugin({
      read: (filePath) => {
        const bytes = scanFiles[filePath]
        if (!bytes) return Promise.reject(new Error(`missing ${filePath}`))
        return Promise.resolve(bytes.slice().buffer)
      },
    })
    const url = splatURL('tileset.json')
    const tileset = (await plugin.fetchData(url)) as {
      asset: { version: string }
      root: { content: { uri: string } }
    }
    expect(tileset.asset.version).toBe('1.1')
    const tileUrl = new URL(tileset.root.content.uri, url).toString()
    const tileBytes = new Uint8Array(
      (await plugin.fetchData(tileUrl)) as ArrayBuffer,
    )
    expect(new TextDecoder().decode(tileBytes.subarray(0, 4))).toBe('glTF')
    expect(new TextDecoder().decode(tileBytes)).toContain(
      'KHR_gaussian_splatting',
    )
    plugin.dispose()

    const splatRef = { objectKey: 'scene/lab/splat', path: 'tileset.json' }
    let layerA = reduceLayer(initialLayer, { type: 'scene', splat: splatRef })
    layerA = reduceLayer(layerA, { type: 'shown' })
    expect(layerA.kind).toBe('shown')

    // 2. Open two independent Scenes. Scene A places a sensor (Camera) and an
    // actuator (Device) inside the same tracked SpatialFrame. Scene B watches
    // an independent frame tree on its own clock.
    let viewerNow = 10_000
    const liveFeed = {
      flowgraphKey: 'flowgraph/cell',
      nodeId: 'tracker',
      port: 'poses',
    }
    const feedKey = trackKey(liveFeed)
    const posesA = new LivePoses(() => viewerNow)
    const posesB = new LivePoses(() => viewerNow)
    posesA.setRecorder(feedKey, 'timeseries/cell-poses')
    posesB.setRecorder(feedKey, 'timeseries/cell-poses')

    const workcellFrame = 'scene/a/frame/workcell'
    const sceneAFrames: KeyedSet<PlacedFrame> = {
      seqno: 1n,
      complete: true,
      keys: ['scene/a/root', workcellFrame],
      rows: new Map([
        [
          'scene/a/root',
          {
            frame: { transform: { position: { x: 0, y: 0, z: 0 }, scale: 1 } },
            objects: [],
          },
        ],
        [
          workcellFrame,
          {
            parent: 'scene/a/root',
            frame: {
              transform: { position: { x: 0, y: 0, z: 0 }, scale: 1 },
              livePose: liveFeed,
            },
            objects: [
              { key: 'camera/depth-sensor', type: CameraTypeID },
              { key: 'device/arm-actuator', type: DeviceTypeID },
            ],
          },
        ],
      ]),
    }

    const benchFrame = 'scene/b/frame/bench'
    const sceneBFrames: KeyedSet<PlacedFrame> = {
      seqno: 1n,
      complete: true,
      keys: ['scene/b/root', benchFrame],
      rows: new Map([
        [
          'scene/b/root',
          {
            frame: { transform: { position: { x: 0, y: 0, z: 0 }, scale: 1 } },
            objects: [],
          },
        ],
        [
          benchFrame,
          {
            parent: 'scene/b/root',
            frame: {
              transform: { position: { x: 0, y: 0, z: 0 }, scale: 1 },
              livePose: liveFeed,
            },
            objects: [{ key: 'device/bench-probe', type: DeviceTypeID }],
          },
        ],
      ]),
    }

    // Load recorded history for Scene A's workcell frame.
    const history = new SceneHistory()
    history.open('timeseries/cell-poses')
    history.apply(
      'timeseries/cell-poses',
      buildRecordedHistory(workcellFrame, 'tracker/vision'),
    )
    const clockA = new SceneClock(
      () => history.through(),
      () => viewerNow,
    )
    const clockB = new SceneClock(
      () => history.through(),
      () => viewerNow,
    )

    // 3. Stream live poses to both Scenes and confirm sensor and actuator
    // share the same composed frame with distinct marker shapes.
    const openedEvent: TrackEvent = {
      kind: 'watch',
      event: { state: { case: 'opened', value: {} } },
    }
    posesA.dispatch(feedKey, openedEvent)
    posesB.dispatch(feedKey, openedEvent)
    posesA.dispatch(
      feedKey,
      poseUnit(workcellFrame, 'tracker/vision', 3000, [1.25, 0.5, -0.75]),
    )
    posesB.dispatch(
      feedKey,
      poseUnit(benchFrame, 'tracker/vision', 3000, [3.0, 0.0, 1.0]),
    )

    const liveA = placedView(sceneAFrames, 'scene/a/root', posesA, null, null)
    const liveB = placedView(sceneBFrames, 'scene/b/root', posesB, null, null)
    expect(liveA.markers).toHaveLength(2)
    expect(liveB.markers).toHaveLength(1)

    const sensorMarker = liveA.markers.find(
      (m) => m.objectKey === 'camera/depth-sensor',
    )!
    const actuatorMarker = liveA.markers.find(
      (m) => m.objectKey === 'device/arm-actuator',
    )!
    expect(sensorMarker.frameKey).toBe(workcellFrame)
    expect(actuatorMarker.frameKey).toBe(workcellFrame)
    expect(sensorMarker.shape.kind).toBe('frustum')
    expect(actuatorMarker.shape.kind).toBe('dot')
    expect(sensorMarker.live).toBe('live')
    expect(actuatorMarker.live).toBe('live')
    expect(sensorMarker.matrix.elements[12]).toBeCloseTo(1.25, 6)
    expect(actuatorMarker.matrix.elements[12]).toBeCloseTo(1.25, 6)
    expect(liveB.markers[0]?.live).toBe('live')
    expect(liveB.markers[0]?.matrix.elements[12]).toBeCloseTo(3.0, 6)

    const markersLayerA = new MarkerLayer()
    const markersLayerB = new MarkerLayer()
    const camera = new PerspectiveCamera()
    markersLayerA.sync(liveA.canvasMarkers)
    markersLayerB.sync(liveB.canvasMarkers)
    markersLayerA.group.updateMatrixWorld(true)
    markersLayerB.group.updateMatrixWorld(true)
    expect(markersLayerA.probe(camera)).toHaveLength(2)
    expect(markersLayerB.probe(camera)).toHaveLength(1)

    // 4. Stop the feed only 150 ms after the last pose (well inside FRESH_MS):
    // it must IMMEDIATELY stop claiming live/current and show its last
    // position and honest 150 ms age.
    viewerNow += 150
    const stopEvent: TrackEvent = {
      kind: 'watch',
      event: {
        state: { case: 'ended', value: { error: 'sensor feed stopped' } },
      },
    }
    posesA.dispatch(feedKey, stopEvent)
    posesB.dispatch(feedKey, stopEvent)

    const stoppedImmediately = placedView(
      sceneAFrames,
      'scene/a/root',
      posesA,
      null,
      null,
    )
    for (const marker of stoppedImmediately.markers) {
      expect(marker.live).toBe('ended')
      expect(marker.live).not.toBe('live')
      expect(marker.liveLastPosition?.position).toEqual({
        x: 1.25,
        y: 0.5,
        z: -0.75,
      })
      expect(marker.liveAgeMs).toBe(150)
    }

    // Advance time to 4.2 s after the last pose and render PlacedList, status
    // notes and ComparePanel for the stopped feed.
    viewerNow += 4050
    const stoppedA = placedView(
      sceneAFrames,
      'scene/a/root',
      posesA,
      null,
      null,
    )
    const notes = placedNotes(stoppedA.unplaced, undefined, stoppedA.markers)
    expect(notes).toEqual([
      'camera/depth-sensor: Stopped, last pos (1.250, 0.500, -0.750) m, age 4.2 s',
      'device/arm-actuator: Stopped, last pos (1.250, 0.500, -0.750) m, age 4.2 s',
    ])

    const stoppedComp = buildSceneComparison(
      workcellFrame,
      posesA.effectiveNowMs(),
      history,
      posesA,
      true,
    )
    expect(stoppedComp.observations).toHaveLength(1)
    expect(stoppedComp.observations?.[0]?.status).toBe(ObservationStatus.STALE)
    expect(stoppedComp.observations?.[0]?.ageMs).toBe(4200n)

    const onCompare = vi.fn()
    const onOpen = vi.fn()
    const onClose = vi.fn()
    const { rerender } = render(
      <div>
        <PlacedList
          markers={stoppedA.markers}
          onCompare={onCompare}
          onOpen={onOpen}
        />
        <ComparePanel comparison={stoppedComp} onClose={onClose} />
        <TimeBar
          clock={clockA}
          state={clockA.getState()}
          history={history}
          onWant={() => {}}
        />
      </div>,
    )

    // PlacedList displays Stopped, last known position and 4.2 s age, never Live.
    const listText = screen.getByLabelText('Placed things').textContent ?? ''
    expect(listText).toContain('Stopped')
    expect(listText).toContain('last pos (1.250, 0.500, -0.750) m')
    expect(listText).toContain('(age 4.2 s)')
    expect(listText).not.toContain('Live')

    // ComparePanel and its text readout show stale, last position and 4.2 s age.
    const readout = screen.getByTestId('pose-comparison-readout')
    expect(readout.textContent).toBe(formatPoseComparison(stoppedComp))
    expect(readout.textContent).toContain('pos (1.250, 0.500, -0.750) m')
    expect(readout.textContent).toContain('age 4.2 s')
    expect(readout.textContent).toContain('stale')
    expect(readout.textContent).not.toContain('| observed')

    // 5. Scrub Scene A backward to t=2000 via TimeBar, then into the gap at
    // t=2500, while Scene B stays on its own live clock.
    const slider = screen.getByLabelText('Time')
    fireEvent.change(slider, { target: { value: '2000' } })
    expect(clockA.getState()).toEqual({ kind: 'paused', at: 2000 })
    expect(clockB.getState()).toEqual({ kind: 'live' })

    const scrubbedA = placedView(
      sceneAFrames,
      'scene/a/root',
      posesA,
      { clock: clockA, history },
      null,
    )
    expect(scrubbedA.markers).toHaveLength(2)
    for (const marker of scrubbedA.markers) {
      expect(marker.live).toBe('history')
      expect(marker.matrix.elements[12]).toBeCloseTo(0.5, 4)
      expect(marker.matrix.elements[13]).toBeCloseTo(0.2, 4)
    }
    markersLayerA.sync(scrubbedA.canvasMarkers)
    markersLayerA.group.updateMatrixWorld(true)
    for (const probed of markersLayerA.probe(camera)) {
      expect(probed.world[0]).toBeCloseTo(0.5, 4)
    }

    // Scene B remains independently on its stopped live feed at its last spot.
    const stillStoppedB = placedView(
      sceneBFrames,
      'scene/b/root',
      posesB,
      null,
      null,
    )
    expect(stillStoppedB.markers[0]?.live).toBe('ended')
    expect(stillStoppedB.markers[0]?.liveLastPosition?.position?.x).toBeCloseTo(
      3.0,
      6,
    )

    // Scrub Scene A into the recorded gap at t=2500.
    fireEvent.change(slider, { target: { value: '2500' } })
    const gappedA = placedView(
      sceneAFrames,
      'scene/a/root',
      posesA,
      { clock: clockA, history },
      null,
    )
    for (const marker of gappedA.markers) {
      expect(marker.live).toBe('gap')
    }

    // 6. Advance time by 2 more seconds (total age 6.2 s) and return Scene A
    // to live via the Live button. Because the feed is still stopped, it must
    // return to Stopped with its last position and 6.2 s age, never Live.
    viewerNow += 2000
    rerender(
      <div>
        <PlacedList
          markers={gappedA.markers}
          onCompare={onCompare}
          onOpen={onOpen}
        />
        <TimeBar
          clock={clockA}
          state={clockA.getState()}
          history={history}
          onWant={() => {}}
        />
      </div>,
    )
    fireEvent.click(screen.getByRole('button', { name: 'Live' }))
    expect(clockA.getState()).toEqual({ kind: 'live' })

    const returnedA = placedView(
      sceneAFrames,
      'scene/a/root',
      posesA,
      null,
      null,
    )
    for (const marker of returnedA.markers) {
      expect(marker.live).toBe('ended')
      expect(marker.liveLastPosition?.position).toEqual({
        x: 1.25,
        y: 0.5,
        z: -0.75,
      })
      expect(marker.liveAgeMs).toBe(6200)
    }
    const returnedNotes = placedNotes(
      returnedA.unplaced,
      undefined,
      returnedA.markers,
    )
    expect(returnedNotes).toEqual([
      'camera/depth-sensor: Stopped, last pos (1.250, 0.500, -0.750) m, age 6.2 s',
      'device/arm-actuator: Stopped, last pos (1.250, 0.500, -0.750) m, age 6.2 s',
    ])

    // When the feed later reconnects and emits a new pose, both sensor and
    // actuator return cleanly to Live at the new position.
    posesA.dispatch(feedKey, {
      kind: 'watch',
      event: {
        state: {
          case: 'device',
          value: { state: DeviceAvailabilityState.ONLINE },
        },
      },
    })
    posesA.dispatch(feedKey, openedEvent)
    posesA.dispatch(
      feedKey,
      poseUnit(workcellFrame, 'tracker/vision', 9500, [2.0, 0.5, -0.75]),
    )
    const resumedA = placedView(
      sceneAFrames,
      'scene/a/root',
      posesA,
      null,
      null,
    )
    for (const marker of resumedA.markers) {
      expect(marker.live).toBe('live')
      expect(marker.matrix.elements[12]).toBeCloseTo(2.0, 6)
    }
    expect(placedNotes(resumedA.unplaced, undefined, resumedA.markers)).toEqual(
      [],
    )

    markersLayerA.dispose()
    markersLayerB.dispose()
    clockA.dispose()
    clockB.dispose()
    posesA.dispose()
    posesB.dispose()
  })
})
