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
})
