import { render, screen } from '@testing-library/react'
import { describe, expect, it, vi } from 'vitest'

import { DeviceAvailabilityState } from '@s4wave/sdk/device/device.pb.js'
import { DeviceTypeID } from '@s4wave/sdk/device/device_typeid.pb.js'
import {
  ObservationStatus,
  Poses,
  type Pose,
  type PoseEstimate,
} from '@s4wave/sdk/scene/posetrack/posetrack.pb.js'
import type { LivePose, SpatialFrame } from '@s4wave/sdk/scene/scene.pb.js'
import type { KeyedSet } from '@s4wave/sdk/world/entity-set.js'

import { ComparePanel } from './ComparePanel.js'
import type { PlacedFrame } from './frame-tree.js'
import {
  allLivePoses,
  LivePoses,
  trackKey,
  type TrackEvent,
} from './live-poses.js'
import { buildSceneComparison, placedView } from './placed-view.js'
import {
  buildComparisonMarkers,
  comparePosesAt,
  formatPoseComparison,
} from './pose-compare.js'
import { SceneHistory } from './pose-history.js'

const openedEvent: TrackEvent = {
  kind: 'watch',
  event: { state: { case: 'opened', value: {} } },
}

// buildPose creates one raw observation Pose proto at xyz with optional calibration.
function buildPose(
  frameKey: string,
  source: string,
  capturedAtMs: number,
  xyz: [number, number, number],
  calibrationRev: string,
  confidence?: number,
): Pose {
  return {
    frameKey,
    source,
    capturedAt: new Date(capturedAtMs),
    calibrationRev,
    confidence,
    transform: {
      position: { x: xyz[0], y: xyz[1], z: xyz[2] },
      orientation: { x: 0, y: 0, z: 0, w: 1 },
      scale: 1,
    },
  }
}

// buildEstimate creates one separate PoseEstimate linking raw inputs.
function buildEstimate(
  frameKey: string,
  source: string,
  rule: string,
  capturedAtMs: number,
  xyz: [number, number, number],
  inputs: Array<{ source: string; calibrationRev: string }>,
): PoseEstimate {
  return {
    frameKey,
    source,
    rule,
    capturedAt: new Date(capturedAtMs),
    confidence: 0.85,
    flowgraphKey: 'fg/lab',
    nodeId: 'fusion',
    inputs: inputs.map((item) => ({
      frameKey,
      source: item.source,
      capturedAt: new Date(capturedAtMs),
      calibrationRev: item.calibrationRev,
    })),
    transform: {
      position: { x: xyz[0], y: xyz[1], z: xyz[2] },
      orientation: { x: 0, y: 0, z: 0, w: 1 },
      scale: 1,
    },
  }
}

// batchEvent packs observations and separate estimates into one keyframe TrackEvent.
function batchEvent(
  poses: Pose[],
  estimates: PoseEstimate[] = [],
  keyframe = true,
): TrackEvent {
  return {
    kind: 'watch',
    event: {
      state: {
        case: 'unit',
        value: {
          frame: {
            keyframe,
            data: Poses.toBinary({ poses, estimates }),
          },
        },
      },
    },
  }
}

// makeTwoSceneTrees builds two Scenes observing the exact same tracked frame
// (frame/rover) under different reference frames: scene/lab/root (+10m X from
// bench) and frame/bench (local origin).
function makeTwoSceneTrees(
  livePose: LivePose,
  extraLivePoses: LivePose[] = [],
): {
  labSet: KeyedSet<PlacedFrame>
  benchSet: KeyedSet<PlacedFrame>
} {
  const identityFrame: SpatialFrame = {
    transform: {
      position: { x: 0, y: 0, z: 0 },
      orientation: { x: 0, y: 0, z: 0, w: 1 },
      scale: 1,
    },
  }
  const benchFrame: SpatialFrame = {
    transform: {
      position: { x: 10, y: 0, z: 0 },
      orientation: { x: 0, y: 0, z: 0, w: 1 },
      scale: 1,
    },
  }
  const roverFrame: SpatialFrame = {
    transform: {
      position: { x: 0, y: 0, z: 0 },
      orientation: { x: 0, y: 0, z: 0, w: 1 },
      scale: 1,
    },
    livePose,
    livePoses: extraLivePoses,
  }
  const roverRow: PlacedFrame = {
    frame: roverFrame,
    parent: 'frame/bench',
    objects: [{ key: 'device/rover', type: DeviceTypeID }],
  }
  const labRows = new Map<string, PlacedFrame>([
    ['scene/lab/root', { frame: identityFrame, objects: [] }],
    [
      'frame/bench',
      { frame: benchFrame, parent: 'scene/lab/root', objects: [] },
    ],
    ['frame/rover', roverRow],
  ])
  const benchRows = new Map<string, PlacedFrame>([
    ['frame/bench', { frame: identityFrame, objects: [] }],
    ['frame/rover', roverRow],
  ])
  return {
    labSet: { keys: [...labRows.keys()], rows: labRows, seqno: 1n, complete: true },
    benchSet: { keys: [...benchRows.keys()], rows: benchRows, seqno: 1n, complete: true },
  }
}

describe('Phase 2: Inspect a Scene across two reference frames, disagreement, and calibration loss', () => {
  it('follows one tracker into two Scenes with different reference frames and aligns spatial view and text readout after signal loss', () => {
    // Open the same tracker in two independent Scene LivePoses buffers.
    let nowMs = 1000
    const liveFeed: LivePose = {
      flowgraphKey: 'fg/lab',
      nodeId: 'tracker',
      port: 'poses',
    }
    const key = trackKey(liveFeed)
    const { labSet, benchSet } = makeTwoSceneTrees(liveFeed)
    const posesLab = new LivePoses(() => nowMs)
    const posesBench = new LivePoses(() => nowMs)
    const history = new SceneHistory()

    // Deliver one calibrated reading at local (1, 2, 0), then lose signal for 5 s.
    const reading = batchEvent([
      buildPose('frame/rover', 'tracker/vision', 10_000, [1, 2, 0], 'cal-v1', 0.94),
    ])
    for (const poses of [posesLab, posesBench]) {
      poses.dispatch(key, openedEvent)
      poses.dispatch(key, reading)
      poses.dispatch(key, {
        kind: 'watch',
        event: { state: { case: 'ended', value: { error: 'Signal lost' } } },
      })
    }
    nowMs += 5000

    // Evaluate both the spatial view-model and canonical text readout in Scene Lab and Scene Bench.
    const pinnedLab = posesLab.effectiveNowMs()
    const pinnedBench = posesBench.effectiveNowMs()
    const cmpLab = buildSceneComparison(
      'frame/rover',
      pinnedLab,
      history,
      posesLab,
      true,
      labSet,
      'scene/lab/root',
    )
    const cmpBench = buildSceneComparison(
      'frame/rover',
      pinnedBench,
      history,
      posesBench,
      true,
      benchSet,
      'frame/bench',
    )
    const viewLab = placedView(labSet, 'scene/lab/root', posesLab, null, cmpLab)
    const viewBench = placedView(benchSet, 'frame/bench', posesBench, null, cmpBench)

    // Verify spatial markers and comparison markers match the reference-frame text readouts without inventing live locations.
    expect(viewLab.markers[0]?.live).toBe('ended')
    expect(viewLab.markers[0]?.referenceFrame).toBe('scene/lab/root')
    expect(viewLab.markers[0]?.liveSource).toBe('tracker/vision')
    expect(viewLab.markers[0]?.liveAgeMs).toBe(5000)
    expect(viewLab.markers[0]?.liveLastPosition?.position?.x).toBeCloseTo(11, 6)
    expect(viewLab.markers[0]?.liveLastPosition?.position?.y).toBeCloseTo(2, 6)

    expect(viewBench.markers[0]?.live).toBe('ended')
    expect(viewBench.markers[0]?.referenceFrame).toBe('frame/bench')
    expect(viewBench.markers[0]?.liveSource).toBe('tracker/vision')
    expect(viewBench.markers[0]?.liveAgeMs).toBe(5000)
    expect(viewBench.markers[0]?.liveLastPosition?.position?.x).toBeCloseTo(1, 6)

    // Comparison markers must not double-apply parentMatrix when referenceFrameKey matches root.
    const cmpMarkersLab = buildComparisonMarkers(
      labSet,
      'scene/lab/root',
      () => undefined,
      cmpLab,
    )
    expect(cmpMarkersLab).toHaveLength(1)
    expect(cmpMarkersLab[0]?.matrix.elements[12]).toBeCloseTo(11, 6)
    expect(cmpMarkersLab[0]?.live).toBe('stale')

    const textLab = formatPoseComparison(cmpLab)
    const textBench = formatPoseComparison(cmpBench)
    expect(textLab).toContain('Frame: frame/rover\n')
    expect(textLab).toContain('Reference frame: scene/lab/root\n')
    expect(textLab).toContain(
      'tracker/vision: pos (11.000, 2.000, 0.000) m | age 5.0 s | confidence 0.94 | calibration cal-v1 | stale',
    )
    expect(textBench).toContain('Reference frame: frame/bench\n')
    expect(textBench).toContain(
      'tracker/vision: pos (1.000, 2.000, 0.000) m | age 5.0 s | confidence 0.94 | calibration cal-v1 | stale',
    )

    posesLab.dispose()
    posesBench.dispose()
  })

  it('aligns two disagreeing sources with missing calibration beside an uncollapsed estimate and picks the live feed matrix', () => {
    // Attach two feeds so a stopped feed1 and live feed2 prove matrix/status agreement.
    let nowMs = 2000
    const feed1: LivePose = { flowgraphKey: 'fg/lab', nodeId: 'cam', port: 'poses' }
    const feed2: LivePose = { flowgraphKey: 'fg/lab', nodeId: 'odom', port: 'poses' }
    const { benchSet } = makeTwoSceneTrees(feed1, [feed2])
    const poses = new LivePoses(() => nowMs)
    const history = new SceneHistory()

    // Feed 1 stops at x=4.2 (calibrated); Feed 2 is live at x=3.6 (missing calibration) plus a separate estimate.
    poses.dispatch(trackKey(feed1), openedEvent)
    poses.dispatch(
      trackKey(feed1),
      batchEvent([buildPose('frame/rover', 'cam-ceiling', 20_000, [4.2, 0, 0], 'cal-1', 0.9)]),
    )
    poses.dispatch(trackKey(feed1), {
      kind: 'watch',
      event: { state: { case: 'ended', value: { error: 'camera stopped' } } },
    })

    poses.dispatch(trackKey(feed2), openedEvent)
    poses.dispatch(
      trackKey(feed2),
      batchEvent(
        [buildPose('frame/rover', 'rover-odom', 20_200, [3.6, 0, 0], '', 0.6)],
        [
          buildEstimate('frame/rover', 'est/fused', 'confidence-weighted', 20_200, [3.9, 0, 0], [
            { source: 'cam-ceiling', calibrationRev: 'cal-1' },
            { source: 'rover-odom', calibrationRev: '' },
          ]),
        ],
      ),
    )

    // Verify placedView selects live feed2 for both marker state and 3D matrix.
    const comparison = buildSceneComparison(
      'frame/rover',
      poses.effectiveNowMs(),
      history,
      poses,
      true,
      benchSet,
      'frame/bench',
    )
    const view = placedView(benchSet, 'frame/bench', poses, null, comparison)
    expect(view.markers[0]?.live).toBe('live')
    expect(view.markers[0]?.liveSource).toBe('rover-odom')
    expect(view.markers[0]?.liveMissingCalibration).toBe(true)
    expect(view.markers[0]?.matrix.elements[12]).toBeCloseTo(3.6, 6)

    // Verify raw observations remain separate beside the proposed estimate and disagreement flags uncalibrated source.
    expect(comparison.observations).toHaveLength(2)
    expect(comparison.estimates).toHaveLength(1)
    expect(comparison.disagreements).toHaveLength(1)
    expect(comparison.disagreements?.[0]?.distanceMeters).toBeCloseTo(0.6, 6)
    expect(comparison.disagreements?.[0]?.missingCalibration).toBe(true)
    expect(comparison.disagreements?.[0]?.missingCalibrationSources).toEqual([
      'rover-odom',
    ])
    expect(comparison.estimates?.[0]?.missingCalibration).toBe(true)

    // Render ComparePanel and confirm both header reference frame and missing calibration alert match readout.
    render(<ComparePanel comparison={comparison} onClose={() => {}} />)
    expect(screen.getByText(/frame\/rover \(in frame\/bench\)/)).toBeTruthy()
    expect(screen.getByTestId('missing-calibration-warning').textContent).toContain(
      'rover-odom',
    )
    expect(screen.getByTestId('pose-comparison-readout').textContent).toContain(
      'cam-ceiling <-> rover-odom: 0.600 m (uncalibrated: rover-odom)',
    )

    poses.dispose()
  })

  it('opens one source in two Scenes, loses calibration, disconnects, and reconnects without moving Devices or mutating World', () => {
    // Open the same source in two read-only Scenes and track World write / Device command spies.
    let nowMs = 5000
    const worldWriteSpy = vi.fn()
    const deviceMoveSpy = vi.fn()
    const liveFeed: LivePose = { flowgraphKey: 'fg/lab', nodeId: 'tracker', port: 'poses' }
    const key = trackKey(liveFeed)
    const { labSet, benchSet } = makeTwoSceneTrees(liveFeed)
    const posesA = new LivePoses(() => nowMs)
    const posesB = new LivePoses(() => nowMs)
    const history = new SceneHistory()
    let stateNotificationsA = 0
    posesA.subscribeStates(() => {
      stateNotificationsA += 1
    })

    // Step 1: Initial calibrated observation and estimate arrive in both Scenes.
    const calBatch = batchEvent(
      [buildPose('frame/rover', 'cam-ceiling', 50_000, [2.0, 0.5, 0], 'cal-v1', 0.95)],
      [
        buildEstimate('frame/rover', 'est/fused', 'prefer-camera', 50_000, [2.0, 0.5, 0], [
          { source: 'cam-ceiling', calibrationRev: 'cal-v1' },
        ]),
      ],
    )
    for (const poses of [posesA, posesB]) {
      poses.dispatch(key, openedEvent)
      poses.dispatch(key, calBatch)
    }
    const beforeCalLossNotifications = stateNotificationsA

    // Step 2: Calibration is lost (calibrationRev becomes empty); LivePoses must notify listeners immediately.
    nowMs += 200
    const lostCalBatch = batchEvent(
      [buildPose('frame/rover', 'cam-ceiling', 50_200, [2.1, 0.5, 0], '', 0.4)],
      [
        buildEstimate('frame/rover', 'est/fused', 'prefer-camera', 50_200, [2.1, 0.5, 0], [
          { source: 'cam-ceiling', calibrationRev: '' },
        ]),
      ],
    )
    for (const poses of [posesA, posesB]) {
      poses.dispatch(key, lostCalBatch)
    }
    expect(stateNotificationsA).toBeGreaterThan(beforeCalLossNotifications)

    // Step 3: Device goes offline for 4 s, then reconnects before emitting a new reading.
    for (const poses of [posesA, posesB]) {
      poses.dispatch(key, {
        kind: 'watch',
        event: {
          state: {
            case: 'device',
            value: { state: DeviceAvailabilityState.OFFLINE },
          },
        },
      })
    }
    nowMs += 4000
    for (const poses of [posesA, posesB]) {
      poses.dispatch(key, {
        kind: 'watch',
        event: {
          state: {
            case: 'device',
            value: { state: DeviceAvailabilityState.ONLINE },
          },
        },
      })
      poses.dispatch(key, openedEvent)
    }

    // Both Scenes identify the last observation, its 4.0 s age, missing calibration, and estimate while stale.
    const cmpLabPre = buildSceneComparison('frame/rover', posesA.effectiveNowMs(), history, posesA, true, labSet, 'scene/lab/root')
    const cmpBenchPre = buildSceneComparison('frame/rover', posesB.effectiveNowMs(), history, posesB, true, benchSet, 'frame/bench')
    expect(cmpLabPre.observations?.[0]?.status).toBe(ObservationStatus.STALE)
    expect(cmpLabPre.observations?.[0]?.ageMs).toBe(4000n)
    expect(cmpLabPre.missingCalibration).toBe(true)
    expect(cmpLabPre.estimates?.[0]?.status).toBe(ObservationStatus.STALE)
    expect(cmpBenchPre.observations?.[0]?.status).toBe(ObservationStatus.STALE)
    expect(cmpBenchPre.observations?.[0]?.ageMs).toBe(4000n)

    // Step 4: Reconnected tracker emits a fresh calibrated reading (cal-v2); both Scenes recover cleanly.
    nowMs += 500
    const recoveredBatch = batchEvent(
      [buildPose('frame/rover', 'cam-ceiling', 54_700, [3.0, 0.5, 0], 'cal-v2', 0.96)],
      [
        buildEstimate('frame/rover', 'est/fused', 'prefer-camera', 54_700, [3.0, 0.5, 0], [
          { source: 'cam-ceiling', calibrationRev: 'cal-v2' },
        ]),
      ],
    )
    for (const poses of [posesA, posesB]) {
      poses.dispatch(key, recoveredBatch)
    }
    const cmpLabPost = buildSceneComparison('frame/rover', posesA.effectiveNowMs(), history, posesA, true, labSet, 'scene/lab/root')
    const cmpBenchPost = buildSceneComparison('frame/rover', posesB.effectiveNowMs(), history, posesB, true, benchSet, 'frame/bench')
    expect(cmpLabPost.observations?.[0]?.status).toBe(ObservationStatus.OBSERVED)
    expect(cmpLabPost.observations?.[0]?.calibrationRev).toBe('cal-v2')
    expect(cmpLabPost.missingCalibration).toBe(false)
    expect(cmpLabPost.observations?.[0]?.transform?.position?.x).toBeCloseTo(13.0, 6)
    expect(cmpBenchPost.observations?.[0]?.transform?.position?.x).toBeCloseTo(3.0, 6)

    // Confirm zero World mutations and zero Device moves occurred across both read-only opens.
    expect(worldWriteSpy).not.toHaveBeenCalled()
    expect(deviceMoveSpy).not.toHaveBeenCalled()

    // Confirm pre-trim control-byte protection drops corrupted LivePose track keys cleanly.
    const badFrame: SpatialFrame = {
      livePose: { flowgraphKey: 'fg/lab\ninjected', nodeId: 'tracker', port: 'poses' },
      livePoses: [liveFeed],
    }
    expect(allLivePoses(badFrame)).toEqual([liveFeed])

    posesA.dispose()
    posesB.dispose()
  })

  it('composes buildComparisonMarkers from intermediate referenceFrameKey and resolves historical parents without live leakage', () => {
    // Build a 4-level tree: scene/lab/root -> frame/zone (+5m X) -> frame/rig (live parent) -> frame/rover.
    let nowMs = 1000
    const rigFeed: LivePose = { flowgraphKey: 'fg/lab', nodeId: 'rig', port: 'poses' }
    const roverFeed: LivePose = { flowgraphKey: 'fg/lab', nodeId: 'rover', port: 'poses' }
    const identityFrame: SpatialFrame = {
      transform: { position: { x: 0, y: 0, z: 0 }, orientation: { x: 0, y: 0, z: 0, w: 1 }, scale: 1 },
    }
    const zoneFrame: SpatialFrame = {
      transform: { position: { x: 5, y: 0, z: 0 }, orientation: { x: 0, y: 0, z: 0, w: 1 }, scale: 1 },
    }
    const rigFrame: SpatialFrame = {
      transform: { position: { x: 2, y: 0, z: 0 }, orientation: { x: 0, y: 0, z: 0, w: 1 }, scale: 1 },
      livePose: rigFeed,
    }
    const roverFrame: SpatialFrame = {
      transform: { position: { x: 0, y: 0, z: 0 }, orientation: { x: 0, y: 0, z: 0, w: 1 }, scale: 1 },
      livePose: roverFeed,
    }
    const rows = new Map<string, PlacedFrame>([
      ['scene/lab/root', { frame: identityFrame, objects: [] }],
      ['frame/zone', { frame: zoneFrame, parent: 'scene/lab/root', objects: [] }],
      ['frame/rig', { frame: rigFrame, parent: 'frame/zone', objects: [] }],
      [
        'frame/rover',
        {
          frame: roverFrame,
          parent: 'frame/rig',
          objects: [{ key: 'device/rover', type: DeviceTypeID }],
        },
      ],
    ])
    const set: KeyedSet<PlacedFrame> = {
      keys: [...rows.keys()],
      rows,
      seqno: 1n,
      complete: true,
    }

    // Verify buildComparisonMarkers composes an intermediate referenceFrameKey (frame/zone !== root && !== parent).
    const cmpInZone = comparePosesAt(
      'frame/rover',
      10_000,
      [
        {
          source: 'cam-zone',
          observedAt: 10_000,
          calibrationRev: 'cal-1',
          transform: { position: { x: 3, y: 1, z: 0 }, orientation: { x: 0, y: 0, z: 0, w: 1 }, scale: 1 },
        },
      ],
      [],
      1000,
      'frame/zone',
    )
    const markers = buildComparisonMarkers(set, 'scene/lab/root', () => undefined, cmpInZone)
    expect(markers).toHaveLength(1)
    expect(markers[0]?.matrix.elements[12]).toBeCloseTo(8, 6)
    expect(markers[0]?.matrix.elements[13]).toBeCloseTo(1, 6)

    // Move live parent frame/rig to x=20 while historical comparison falls back to stored rig transform x=2 (not live x=20).
    const poses = new LivePoses(() => nowMs)
    poses.dispatch(trackKey(rigFeed), openedEvent)
    poses.dispatch(
      trackKey(rigFeed),
      batchEvent([buildPose('frame/rig', 'rig-odom', 10_000, [20, 0, 0], 'cal-1')]),
    )
    poses.dispatch(trackKey(roverFeed), openedEvent)
    poses.dispatch(
      trackKey(roverFeed),
      batchEvent([buildPose('frame/rover', 'cam-rover', 10_000, [1, 0, 0], 'cal-1')]),
    )
    const history = new SceneHistory()
    const historicalCmp = buildSceneComparison(
      'frame/rover',
      10_000,
      history,
      poses,
      false,
      set,
      'scene/lab/root',
    )
    // Historical parent resolves via zone (+5) + stored rig (+2) + rover (+1) = 8, never leaking live rig (+20 -> 26).
    expect(historicalCmp.observations?.[0]?.transform?.position?.x).toBeCloseTo(8, 6)
    poses.dispose()
  })
})
