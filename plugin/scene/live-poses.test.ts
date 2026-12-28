import { afterEach, describe, expect, it, vi } from 'vitest'

import { DeviceAvailabilityState } from '@s4wave/sdk/device/device.pb.js'
import type { NodeTrackEvent } from '@s4wave/sdk/flowgraph/flowgraph.pb.js'
import { Poses } from '@s4wave/sdk/scene/posetrack/posetrack.pb.js'

import { FRESH_MS, LivePoses, trackKey, type TrackEvent } from './live-poses.js'

const live = { flowgraphKey: 'fg', nodeId: 'detector', port: 'poses' }
const key = trackKey(live)

// device is the Device's reachability report.
function device(state: DeviceAvailabilityState): TrackEvent {
  const event: NodeTrackEvent = { state: { case: 'device', value: { state } } }
  return { kind: 'watch', event }
}

const online = device(DeviceAvailabilityState.ONLINE)
const offline = device(DeviceAvailabilityState.OFFLINE)
const opened: TrackEvent = {
  kind: 'watch',
  event: { state: { case: 'opened', value: {} } },
}
const ended: TrackEvent = {
  kind: 'watch',
  event: { state: { case: 'ended', value: { error: 'refused' } } },
}

// unit carries the poses of frames at x, captured at ms.
function unit(
  keyframe: boolean,
  ms: number,
  frames: Record<string, number>,
): TrackEvent {
  const data = Poses.toBinary({
    poses: Object.entries(frames).map(([frameKey, x]) => ({
      frameKey,
      transform: { position: { x, y: 0, z: 0 }, scale: 1 },
      capturedAt: new Date(ms),
    })),
  })
  return {
    kind: 'watch',
    event: { state: { case: 'unit', value: { frame: { keyframe, data } } } },
  }
}

afterEach(() => {
  vi.useRealTimers()
})

describe('LivePoses', () => {
  it('follows a track from connecting to live, stale, offline and back', () => {
    vi.useFakeTimers()
    const poses = new LivePoses(() => Date.now())
    let changes = 0
    poses.subscribeStates(() => changes++)
    const state = () => poses.state(live, 'frame/cam')

    // Online is still connecting until the Device admits the track.
    poses.dispatch(key, online)
    expect(state()).toBe('connecting')
    poses.dispatch(key, opened)
    expect(state()).toBe('stale')
    expect(poses.transform(live, 'frame/cam')).toBeUndefined()

    // A pose is live for a second, then the timer marks it stale.
    poses.dispatch(key, unit(true, 10, { 'frame/cam': 1 }))
    expect(state()).toBe('live')
    expect(poses.transform(live, 'frame/cam')?.position?.x).toBe(1)
    const before = changes
    vi.advanceTimersByTime(FRESH_MS / 2)
    poses.dispatch(key, unit(false, 20, { 'frame/cam': 2 }))
    expect(changes).toBe(before)
    vi.advanceTimersByTime(FRESH_MS / 2 + 1)
    expect(state()).toBe('live')
    vi.advanceTimersByTime(FRESH_MS / 2)
    expect(state()).toBe('stale')
    expect(changes).toBe(before + 1)

    // A keyframe resending the same capture time does not refresh it.
    poses.dispatch(key, unit(true, 20, { 'frame/cam': 2 }))
    expect(state()).toBe('stale')

    // Offline holds the last spot, ignores a unit sent before the server
    // saw the Device go, and connects again when it returns.
    poses.dispatch(key, offline)
    poses.dispatch(key, unit(false, 30, { 'frame/cam': 3 }))
    expect(state()).toBe('offline')
    expect(poses.transform(live, 'frame/cam')?.position?.x).toBe(2)
    poses.dispatch(key, online)
    expect(state()).toBe('connecting')
  })

  it('ends a refused track and subscribes again on the next online report', () => {
    const poses = new LivePoses(() => 0)
    poses.dispatch(key, online)
    poses.dispatch(key, opened)
    poses.dispatch(key, ended)
    expect(poses.state(live, 'frame/cam')).toBe('ended')
    expect(poses.message(live)).toBe('refused')
    poses.dispatch(key, online)
    expect(poses.state(live, 'frame/cam')).toBe('connecting')
  })

  it('forgets a frame a keyframe leaves out', () => {
    const poses = new LivePoses(() => 0)
    poses.dispatch(key, opened)
    poses.dispatch(key, unit(true, 1, { a: 1, b: 1 }))
    poses.dispatch(key, unit(true, 2, { a: 2 }))
    expect(poses.transform(live, 'b')).toBeUndefined()
    expect(poses.state(live, 'b')).toBe('stale')
    expect(poses.state(live, 'a')).toBe('live')
  })

  it('keeps competing source observations and separate linked estimates without overwriting', () => {
    const poses = new LivePoses(() => 1500)
    poses.dispatch(key, opened)
    const data = Poses.toBinary({
      poses: [
        {
          frameKey: 'frame/rover',
          source: 'tracker/camera',
          transform: { position: { x: 3.6, y: 0, z: 0 }, scale: 1 },
          capturedAt: new Date(1000),
          confidence: 0.9,
          calibrationRev: 'cal-1',
        },
        {
          frameKey: 'frame/rover',
          source: 'tracker/odom',
          transform: { position: { x: 4.2, y: 0.8, z: 0 }, scale: 1 },
          capturedAt: new Date(1200),
        },
      ],
      estimates: [
        {
          frameKey: 'frame/rover',
          source: 'estimate/fused',
          transform: { position: { x: 3.8, y: 0.2, z: 0 }, scale: 1 },
          capturedAt: new Date(1200),
          confidence: 0.85,
          rule: 'confidence-weighted',
          flowgraphKey: 'flowgraph/lab',
          nodeId: 'fuse-1',
          inputs: [
            {
              frameKey: 'frame/rover',
              source: 'tracker/camera',
              capturedAt: new Date(1000),
              calibrationRev: 'cal-1',
            },
            {
              frameKey: 'frame/rover',
              source: 'tracker/odom',
              capturedAt: new Date(1200),
            },
          ],
        },
      ],
    })
    poses.dispatch(key, {
      kind: 'watch',
      event: {
        state: { case: 'unit', value: { frame: { keyframe: true, data } } },
      },
    })

    const obs = poses.observations('frame/rover')
    expect(obs).toHaveLength(2)
    expect(obs[0]?.source).toBe('tracker/camera')
    expect(obs[0]?.transform.position?.x).toBe(3.6)
    expect(obs[0]?.confidence).toBe(0.9)
    expect(obs[0]?.calibrationRev).toBe('cal-1')
    expect(obs[1]?.source).toBe('tracker/odom')
    expect(obs[1]?.transform.position?.x).toBe(4.2)
    expect(obs[1]?.confidence).toBeUndefined()
    expect(obs[1]?.calibrationRev).toBe('')

    const ests = poses.estimates('frame/rover')
    expect(ests).toHaveLength(1)
    expect(ests[0]?.source).toBe('estimate/fused')
    expect(ests[0]?.inputs).toHaveLength(2)
  })

  it('preserves last known position and honest viewer-clock age when a feed stops', () => {
    let clock = 5000
    const poses = new LivePoses(() => clock)
    poses.dispatch(key, online)
    poses.dispatch(key, opened)
    poses.dispatch(key, unit(true, 1000, { 'frame/arm': 2.5 }))
    expect(poses.observationStopped('frame/arm', '')).toBe(false)

    // Stopping 200 ms later immediately marks the feed ended/stopped while
    // keeping its last known position and advancing its age.
    clock += 200
    poses.dispatch(key, ended)
    expect(poses.observationStopped('frame/arm', '')).toBe(true)
    const snap1 = poses.snapshot(live, 'frame/arm')
    expect(snap1.state).toBe('ended')
    expect(snap1.transform?.position?.x).toBe(2.5)
    expect(snap1.ageMs).toBe(200)
    expect(poses.effectiveNowMs()).toBe(1200)

    // Further elapsed time advances the stopped feed's age honestly.
    clock += 3800
    const snap2 = poses.snapshot(live, 'frame/arm')
    expect(snap2.state).toBe('ended')
    expect(snap2.ageMs).toBe(4000)
    expect(poses.effectiveNowMs()).toBe(5000)

    // Offline also keeps the last position and honest age.
    poses.dispatch(key, offline)
    const snap3 = poses.snapshot(live, 'frame/arm')
    expect(snap3.state).toBe('offline')
    expect(snap3.transform?.position?.x).toBe(2.5)
    expect(snap3.ageMs).toBe(4000)
  })
})
