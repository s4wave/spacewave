import { act, fireEvent, render, screen } from '@testing-library/react'
import { describe, expect, it, vi } from 'vitest'

import { ObservationStatus } from '@s4wave/sdk/scene/posetrack/posetrack.pb.js'
import {
  CurveInterpolation,
  TrackKind,
  type Timeline,
  type Track,
} from '@s4wave/sdk/timeline/timeline.pb.js'

import { FakeFrames } from './fake-frames.js'
import {
  FakeTimelineRunService,
  type FakeOutputCommandKind,
} from './fake-run-service.js'
import { poseReplayAt, type PoseReplaySeries } from './pose-gap-replay.js'
import { recordingSampleAt } from './recording-comparison.js'
import {
  canArmOutputs,
  canEditKeyframes,
  canScrubPlayhead,
  checkRunInvariants,
  editBlockedReason,
  runStateFromSnapshot,
} from './timeline-run.js'
import { TimelineTransport } from './timeline-transport.js'
import { TimelineWorkspace } from './TimelineWorkspace.js'

const S = 1_000_000_000n

// buildEditableTimeline returns a Timeline with SafetyBounds, two outputs, and a gapped recording.
function buildEditableTimeline(): Timeline {
  const dimTrack: Track = {
    id: 'trk/dim',
    name: 'Dimmer',
    kind: TrackKind.CONTROL,
    clips: [
      {
        id: 'clip/fade',
        name: 'Fade',
        startNs: 0n,
        durationNs: 4n * S,
        body: {
          case: 'control',
          value: {
            channel: 'dimmer',
            lane: {
              target: { case: 'dmx', value: { universe: 1, address: 1 } },
            },
            keyframes: [
              { offsetNs: 0n, value: 0, interpolation: CurveInterpolation.LINEAR },
              { offsetNs: 4n * S, value: 1, interpolation: CurveInterpolation.LINEAR },
            ],
          },
        },
      },
    ],
    recordingRef: {
      sourceKey: 'rec/stage',
      label: 'Stage capture',
      channel: 'dimmer',
      clockOffsetNs: 500_000_000n,
      maxGapNs: S,
      samples: [
        { offsetNs: 0n, value: 0.15, present: true },
        { offsetNs: 500_000_000n, value: 0.6, present: true },
        { offsetNs: S, value: 0, present: false },
        { offsetNs: 1_500_000_000n, value: 0.5, present: true },
        { offsetNs: 3_000_000_000n, value: 0.9, present: true },
      ],
    },
  }
  return {
    name: 'Phase 3 Timeline',
    timebase: { fpsNum: 30, fpsDen: 1 },
    tracks: [
      dimTrack,
      {
        id: 'trk/motor',
        name: 'Motor',
        kind: TrackKind.CONTROL,
        clips: [
          {
            id: 'clip/motor',
            name: 'Motor',
            startNs: 0n,
            durationNs: 4n * S,
            body: {
              case: 'control',
              value: {
                channel: 'speed',
                lane: {
                  target: { case: 'dmx', value: { universe: 1, address: 2 } },
                },
                keyframes: [
                  { offsetNs: 0n, value: 0, interpolation: CurveInterpolation.LINEAR },
                  { offsetNs: 4n * S, value: 1, interpolation: CurveInterpolation.LINEAR },
                ],
              },
            },
          },
        ],
      },
    ],
    segments: [{ id: 'seg/main', name: 'Main', startNs: 0n, durationNs: 4n * S }],
    safetyBounds: {
      minPosition: { x: -10, y: 0, z: -10 },
      maxPosition: { x: 10, y: 10, z: 10 },
      maxLinearSpeedMps: 5,
    },
  }
}

// mockSvgRect provides deterministic SVG geometry in happy-dom for keyframe drag tests.
function mockSvgRect(el: Element) {
  Object.defineProperty(el, 'getBoundingClientRect', {
    configurable: true,
    value: () => ({
      left: 0,
      top: 0,
      width: 400,
      height: 100,
      right: 400,
      bottom: 100,
      x: 0,
      y: 0,
      toJSON: () => ({}),
    }),
  })
}

// flush microtasks and React state updates after async service/editor calls.
async function flush() {
  await act(async () => {
    await new Promise((resolve) => setTimeout(resolve, 0))
  })
}

describe('Phase 3: Inspect time, control playback, missing samples, and offline edit recovery', () => {
  it('enforces explicit state transitions from scrubbing and keyframe editing to arming named outputs', async () => {
    // Wire a FakeTimelineRunService with two named outputs and a watching TimelineTransport.
    const timeline = buildEditableTimeline()
    const dimCalls: FakeOutputCommandKind[] = []
    const motorCalls: FakeOutputCommandKind[] = []
    const service = new FakeTimelineRunService(timeline, {
      defaultTtlMs: 30_000,
      outputSinks: {
        'trk/dim': {
          onLiveCommand: (kind) => {
            dimCalls.push(kind)
          },
          onStop: (kind) => {
            dimCalls.push(kind)
            return { confirmed: true }
          },
        },
        'trk/motor': {
          onLiveCommand: (kind) => {
            motorCalls.push(kind)
          },
          onStop: (kind) => {
            motorCalls.push(kind)
            return { confirmed: true }
          },
        },
      },
    })
    const transport = new TimelineTransport(
      { durationNs: Number(4n * S), lanes: [], segments: [], gates: [], beats: [] },
      service,
      { holderId: 'op/ana', holderName: 'Ana' },
    )
    await flush()

    // Acquire control and verify preview scrubbing/editing guards while STOPPED.
    expect(await transport.requestControl()).toBe(true)
    expect(canScrubPlayhead(transport.getRun())).toBe(true)
    expect(canEditKeyframes(transport.getRun())).toBe(true)
    expect(editBlockedReason(transport.getRun())).toBeNull()
    expect(canArmOutputs(transport.getRun(), 'op/ana', true)).toBe(true)
    expect(checkRunInvariants(transport.getRun())).toEqual([])

    // Scrub and start replay across a gap: zero output commands may fire.
    expect(await transport.seek(1_500_000_000)).toBe(true)
    expect(await transport.startReplay(500_000_000)).toBe(true)
    expect(canScrubPlayhead(transport.getRun())).toBe(true)
    expect(canEditKeyframes(transport.getRun())).toBe(true)
    expect(await transport.press('stop')).toBe(true)
    expect(dimCalls).toHaveLength(0)
    expect(motorCalls).toHaveLength(0)

    // Arm ONLY trk/dim; verify scrubbing and editing guards now block and SEEK is refused.
    expect(await transport.armOutputs(['trk/dim'])).toBe(true)
    const armedRun = transport.getRun()
    expect(armedRun.phase).toBe('armed')
    expect(armedRun.armedOutputIds).toEqual(['trk/dim'])
    expect(canScrubPlayhead(armedRun)).toBe(false)
    expect(canEditKeyframes(armedRun)).toBe(false)
    expect(editBlockedReason(armedRun)).toContain('Stop or disarm')
    expect(dimCalls).toEqual(['arm'])
    expect(motorCalls).toHaveLength(0)

    // Scrubbing while armed must be refused and send zero extra commands to any output.
    expect(await transport.seek(2_000_000_000)).toBe(false)
    expect(dimCalls).toEqual(['arm'])
    expect(motorCalls).toHaveLength(0)
    expect(checkRunInvariants(transport.getRun())).toEqual([])

    // Verify TimelineWorkspace disables keyframe dragging while armed and re-enables after disarm.
    const onPutTrack = vi.fn(async () => {})
    render(
      <TimelineWorkspace
        timeline={timeline}
        timelineRevision={1n}
        onPutTrack={onPutTrack}
        runClient={service}
        holderId="op/ana"
        holderName="Ana"
        frames={new FakeFrames()}
      />,
    )
    await flush()
    const svg = screen.getByTestId('curve-svg-clip/fade')
    mockSvgRect(svg)
    const handle = screen.getByTestId('keyframe-clip/fade-1')
    fireEvent.pointerDown(handle, { pointerId: 1, clientX: 400, clientY: 0 })
    fireEvent.pointerMove(svg, { pointerId: 1, clientX: 200, clientY: 50 })
    fireEvent.pointerUp(svg, { pointerId: 1, clientX: 200, clientY: 50 })
    await flush()
    expect(onPutTrack).not.toHaveBeenCalled()

    // Disarm back to STOPPED and confirm editing is allowed again.
    expect(await transport.press('disarm')).toBe(true)
    await flush()
    expect(canEditKeyframes(transport.getRun())).toBe(true)
    fireEvent.pointerDown(handle, { pointerId: 2, clientX: 400, clientY: 0 })
    fireEvent.pointerMove(svg, { pointerId: 2, clientX: 200, clientY: 50 })
    fireEvent.pointerUp(svg, { pointerId: 2, clientX: 200, clientY: 50 })
    await flush()
    expect(onPutTrack).toHaveBeenCalledTimes(1)

    // Verify disconnected client and genuinely lost lease both block arming cleanly.
    const active = runStateFromSnapshot(
      (await service.GetRunState({})).snapshot!,
    )
    expect(canArmOutputs(active, 'op/ana', true)).toBe(true)
    expect(canArmOutputs(active, 'op/ana', false)).toBe(false)
    service.advanceTime(35_000)
    const lost = runStateFromSnapshot(
      (await service.GetRunState({})).snapshot!,
    )
    expect(lost.lease.status).toBe('lost')
    expect(canArmOutputs(lost, 'op/ana', true)).toBe(false)
    transport.dispose()
  })

  it('surfaces chosen source or explicit gap on missing samples without fabricating interpolated readings', () => {
    // Verify recordingSampleAt across exact sample, contiguous segment, explicit gap, and distance gap.
    const timeline = buildEditableTimeline()
    const track = timeline.tracks![0]!

    const exact = recordingSampleAt(track, S)
    expect(exact).toMatchObject({
      kind: 'sample',
      exactMatch: true,
      sampleOffsetNs: S,
      recorded: 0.6,
    })

    // Between two adjacent present samples within maxGapNs returns real preceding sample, never interpolated.
    const between = recordingSampleAt(track, 750_000_000n)
    expect(between).toMatchObject({
      kind: 'sample',
      exactMatch: false,
      sampleOffsetNs: 500_000_000n,
      recorded: 0.15,
    })

    // Explicit missing sample at 1.5 s and distance gap at 2.75 s return explicit gaps with prior real reading.
    const explicitGap = recordingSampleAt(track, 1_500_000_000n)
    expect(explicitGap).toMatchObject({
      kind: 'gap',
      lastObservedOffsetNs: S,
      lastRecorded: 0.6,
    })
    const distanceGap = recordingSampleAt(track, 2_750_000_000n)
    expect(distanceGap).toMatchObject({
      kind: 'gap',
      lastObservedOffsetNs: 2n * S,
      lastRecorded: 0.5,
    })

    // Verify poseReplayAt evaluates at exact scrubbed atNs: gaps before first frame and past staleAfterMs surface explicitly.
    const series: PoseReplaySeries = {
      frameKey: 'frame/rover',
      sources: ['cam-ceiling', 'rover-odom'],
      estimateRule: 'prefer-camera',
      staleAfterMs: 1000,
      frames: [
        {
          offsetNs: S,
          observations: [
            {
              source: 'cam-ceiling',
              observedAt: 1000,
              calibrationRev: 'cal-1',
              transform: { position: { x: 1, y: 0, z: 0 }, scale: 1 },
            },
            {
              source: 'rover-odom',
              observedAt: 1000,
              calibrationRev: 'cal-1',
              transform: { position: { x: 1.1, y: 0, z: 0 }, scale: 1 },
            },
          ],
          estimates: [],
        },
        {
          offsetNs: 5n * S,
          observations: [
            {
              source: 'cam-ceiling',
              observedAt: 5000,
              calibrationRev: 'cal-1',
              transform: { position: { x: 5, y: 0, z: 0 }, scale: 1 },
            },
          ],
          estimates: [],
        },
      ],
    }

    const beforeFirst = poseReplayAt(series, 500_000_000n)
    expect(beforeFirst?.inGap).toBe(true)
    expect(beforeFirst?.chosenSource).toBeNull()
    expect(beforeFirst?.missingSources).toEqual(['cam-ceiling', 'rover-odom'])
    expect(beforeFirst?.estimateLabel).toBe('Gap: no reading')

    // Scrubbing to 3.0 s (2 s after the 1.0 s sample, exceeding 1 s staleAfterMs) must NOT fake OBSERVED.
    const midGap = poseReplayAt(series, 3n * S)
    expect(midGap?.inGap).toBe(true)
    expect(midGap?.chosenSource).toBeNull()
    expect(midGap?.comparison.observations?.[0]?.status).toBe(ObservationStatus.STALE)
    expect(midGap?.comparison.observations?.[0]?.ageMs).toBe(2000n)

    // At 5.0 s only cam-ceiling is observed while rover-odom is missing: chosenSource names cam-ceiling.
    const partial = poseReplayAt(series, 5n * S)
    expect(partial?.inGap).toBe(true)
    expect(partial?.chosenSource).toBe('cam-ceiling')
    expect(partial?.missingSources).toEqual(['rover-odom'])
  })

  it('preserves offline edits and recovers cleanly on reconnect, handling concurrent revision conflict without silent data loss', async () => {
    // Part A: Clean reconnect after offline outage auto-flushes the preserved local edit with zero data loss.
    const timeline = buildEditableTimeline()
    let isOnline = false
    const committed: Array<{ track: Track; rev: bigint }> = []
    const onPutTrack = vi.fn(async (track: Track, expectedRevision: bigint) => {
      if (!isOnline) {
        throw new Error('Network offline: connection unavailable')
      }
      committed.push({ track, rev: expectedRevision })
    })

    const { rerender } = render(
      <TimelineWorkspace
        timeline={timeline}
        timelineRevision={3n}
        onPutTrack={onPutTrack}
        online={false}
        frames={new FakeFrames()}
      />,
    )

    // Drag keyframe while offline; local edit must be queued instead of dropped.
    const svg = screen.getByTestId('curve-svg-clip/fade')
    mockSvgRect(svg)
    const handle = screen.getByTestId('keyframe-clip/fade-1')
    fireEvent.pointerDown(handle, { pointerId: 1, clientX: 400, clientY: 0 })
    fireEvent.pointerMove(svg, { pointerId: 1, clientX: 200, clientY: 50 })
    fireEvent.pointerUp(svg, { pointerId: 1, clientX: 200, clientY: 50 })
    await flush()

    expect(screen.getByRole('alert').textContent).toContain('Offline: edit saved locally')
    expect(screen.getByRole('button', { name: 'Retry save' })).toBeTruthy()
    expect(committed).toHaveLength(0)

    // Reconnect (online=true): queued edit flushes automatically against baseRevision 3n.
    isOnline = true
    rerender(
      <TimelineWorkspace
        timeline={timeline}
        timelineRevision={3n}
        onPutTrack={onPutTrack}
        online={true}
        frames={new FakeFrames()}
      />,
    )
    await flush()
    expect(committed).toHaveLength(1)
    expect(committed[0]?.rev).toBe(3n)
    expect(screen.queryByRole('alert')).toBeNull()

    // Part B: Concurrent revision conflict on reconnect preserves local draft until operator resolves explicitly.
    let remoteRev = 4n
    const conflictCommitted: Array<{ track: Track; rev: bigint }> = []
    const onPutConflict = vi.fn(
      async (track: Track, expectedRevision: bigint) => {
        if (!isOnline) throw new Error('Network disconnected')
        if (expectedRevision !== remoteRev) {
          throw new Error('timeline revision is stale')
        }
        conflictCommitted.push({ track, rev: expectedRevision })
        remoteRev += 1n
      },
    )

    isOnline = false
    rerender(
      <TimelineWorkspace
        timeline={timeline}
        timelineRevision={4n}
        onPutTrack={onPutConflict}
        online={false}
        frames={new FakeFrames()}
      />,
    )
    fireEvent.pointerDown(handle, { pointerId: 2, clientX: 400, clientY: 0 })
    fireEvent.pointerMove(svg, { pointerId: 2, clientX: 300, clientY: 25 })
    fireEvent.pointerUp(svg, { pointerId: 2, clientX: 300, clientY: 25 })
    await flush()
    expect(screen.getByRole('alert').textContent).toContain('Offline')

    // Another viewer commits revision 5 while this viewer was offline, then this viewer reconnects.
    remoteRev = 5n
    isOnline = true
    rerender(
      <TimelineWorkspace
        timeline={timeline}
        timelineRevision={5n}
        onPutTrack={onPutConflict}
        online={true}
        frames={new FakeFrames()}
      />,
    )
    await flush()

    // Strict retry with baseRevision 4n was refused; conflict is surfaced and local edit is preserved for explicit resolution.
    expect(conflictCommitted).toHaveLength(0)
    expect(screen.getByRole('alert').textContent).toContain('another viewer updated this track')
    const resolveBtn = screen.getByRole('button', { name: 'Save over latest' })
    fireEvent.click(resolveBtn)
    await flush()

    expect(conflictCommitted).toHaveLength(1)
    expect(conflictCommitted[0]?.rev).toBe(5n)
    expect(screen.queryByRole('alert')).toBeNull()
  })

  it('does not loop on offline save errors while online is true, and preserves multi-track offline edits and original baseRevision', async () => {
    // Fix 1 check: transient network error while online=true must call onPutTrack once with zero retry storm.
    const timeline = buildEditableTimeline()
    let failOffline = true
    const calls: Array<{ trackId: string; rev: bigint }> = []
    let remoteRev = 3n
    const onPutTrack = vi.fn(async (track: Track, expectedRevision: bigint) => {
      calls.push({ trackId: track.id ?? '', rev: expectedRevision })
      if (failOffline) {
        throw new Error('Network offline: unreachable')
      }
      if (expectedRevision !== remoteRev) {
        throw new Error('timeline revision is stale')
      }
      remoteRev += 1n
    })

    const { rerender } = render(
      <TimelineWorkspace
        timeline={timeline}
        timelineRevision={3n}
        onPutTrack={onPutTrack}
        online={true}
        frames={new FakeFrames()}
      />,
    )

    const svgDim = screen.getByTestId('curve-svg-clip/fade')
    const svgMotor = screen.getByTestId('curve-svg-clip/motor')
    mockSvgRect(svgDim)
    mockSvgRect(svgMotor)
    const handleDim = screen.getByTestId('keyframe-clip/fade-1')
    const handleMotor = screen.getByTestId('keyframe-clip/motor-1')

    // Edit Track A (trk/dim) while online=true and server returns offline error.
    fireEvent.pointerDown(handleDim, { pointerId: 1, clientX: 400, clientY: 0 })
    fireEvent.pointerMove(svgDim, { pointerId: 1, clientX: 200, clientY: 50 })
    fireEvent.pointerUp(svgDim, { pointerId: 1, clientX: 200, clientY: 50 })
    await flush()
    await flush()
    expect(calls).toEqual([{ trackId: 'trk/dim', rev: 3n }])

    // Fix 2 check: Edit Track B (trk/motor) while Track A is queued; BOTH tracks must remain preserved.
    fireEvent.pointerDown(handleMotor, { pointerId: 2, clientX: 400, clientY: 0 })
    fireEvent.pointerMove(svgMotor, { pointerId: 2, clientX: 250, clientY: 40 })
    fireEvent.pointerUp(svgMotor, { pointerId: 2, clientX: 250, clientY: 40 })
    await flush()
    expect(calls).toEqual([
      { trackId: 'trk/dim', rev: 3n },
      { trackId: 'trk/motor', rev: 3n },
    ])
    expect(screen.getByRole('button', { name: 'Retry save (trk/dim)' })).toBeTruthy()
    expect(screen.getByRole('button', { name: 'Retry save (trk/motor)' })).toBeTruthy()

    // Advance timelineRevision to 4n (simulating another viewer saving), re-edit Track A, and verify Track A keeps baseRevision=3n.
    remoteRev = 4n
    rerender(
      <TimelineWorkspace
        timeline={timeline}
        timelineRevision={4n}
        onPutTrack={onPutTrack}
        online={false}
        frames={new FakeFrames()}
      />,
    )
    fireEvent.pointerDown(handleDim, { pointerId: 3, clientX: 200, clientY: 50 })
    fireEvent.pointerMove(svgDim, { pointerId: 3, clientX: 300, clientY: 20 })
    fireEvent.pointerUp(svgDim, { pointerId: 3, clientX: 300, clientY: 20 })
    await flush()
    // Re-edit on Track A must still send baseRevision 3n, not clobbering with 4n!
    expect(calls[calls.length - 1]).toEqual({ trackId: 'trk/dim', rev: 3n })

    // Now transition online false -> true: both tracks flush strictly with baseRevision 3n and hit stale conflict without losing either track.
    failOffline = false
    rerender(
      <TimelineWorkspace
        timeline={timeline}
        timelineRevision={4n}
        onPutTrack={onPutTrack}
        online={true}
        frames={new FakeFrames()}
      />,
    )
    await flush()
    await flush()
    expect(screen.getByRole('button', { name: 'Save over latest (trk/dim)' })).toBeTruthy()
    expect(screen.getByRole('button', { name: 'Save over latest (trk/motor)' })).toBeTruthy()

    // Explicitly resolve Track A at rev 4n: Track A commits cleanly while Track B stays preserved until resolved.
    fireEvent.click(screen.getByRole('button', { name: 'Save over latest (trk/dim)' }))
    await flush()
    expect(remoteRev).toBe(5n)
    expect(screen.queryByRole('button', { name: 'Save over latest (trk/dim)' })).toBeNull()
    // Only trk/motor remains pending so its single-track resolution button is shown.
    expect(screen.getByRole('button', { name: 'Save over latest' })).toBeTruthy()

    // Rerender with rev 5n and resolve trk/motor cleanly to rev 6n.
    rerender(
      <TimelineWorkspace
        timeline={timeline}
        timelineRevision={5n}
        onPutTrack={onPutTrack}
        online={true}
        frames={new FakeFrames()}
      />,
    )
    fireEvent.click(screen.getByRole('button', { name: 'Save over latest' }))
    await flush()
    expect(remoteRev).toBe(6n)
    expect(screen.queryByRole('alert')).toBeNull()
  })
})
