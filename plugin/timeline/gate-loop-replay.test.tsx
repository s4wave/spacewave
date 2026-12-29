import { act, render, screen } from '@testing-library/react'
import { describe, expect, it } from 'vitest'

import { ObservationStatus } from '@s4wave/sdk/scene/posetrack/posetrack.pb.js'
import {
  GateHoldReason,
  TimelineRunState,
} from '@s4wave/sdk/timeline/runner/runner.pb.js'
import {
  SegmentGateMode,
  type Timeline,
} from '@s4wave/sdk/timeline/timeline.pb.js'

import { FakeFrames } from './fake-frames.js'
import { FakeTimelineRunService } from './fake-run-service.js'
import { PlayheadClock } from './playhead-clock.js'
import {
  poseReplayAt,
  type PoseReplaySeries,
} from './pose-gap-replay.js'
import { buildTimelineModel } from './timeline-model.js'
import {
  operatorBanner,
  runLabel,
  runStateFromSnapshot,
} from './timeline-run.js'
import { TimelineTransport } from './timeline-transport.js'
import { TimelineWorkspace } from './TimelineWorkspace.js'

// S is one second in nanoseconds.
const S = 1_000_000_000n

// flush settles async watch streams and RPC promises.
async function flush() {
  await act(async () => {
    await new Promise((resolve) => setTimeout(resolve, 0))
  })
}

// gateTimeline builds a 4-second Timeline with operator and condition gates.
function gateTimeline(): Timeline {
  return {
    name: 'Gate show',
    timebase: { fpsNum: 30, fpsDen: 1 },
    safetyBounds: { maxLinearSpeedMps: 2, heartbeatTimeoutMs: 500n },
    segments: [
      {
        id: 'seg/op',
        name: 'Cue 1',
        startNs: 0n,
        durationNs: 2n * S,
        gateMode: SegmentGateMode.WAIT_OPERATOR,
        gateLabel: 'Operator ready',
      },
      {
        id: 'seg/cond',
        name: 'Door check',
        startNs: 2n * S,
        durationNs: 2n * S,
        gateMode: SegmentGateMode.WAIT_CONDITION,
        gateLabel: 'Door closed',
        conditionGate: { portName: 'safety/door', maxAgeNs: 500_000_000n },
      },
    ],
  }
}

// gapPoseSeries builds two raw sources with a [1s..2s] tracking gap and one
// continuous Phase 7 estimate spanning 0s..3s.
function gapPoseSeries(): PoseReplaySeries {
  const est = (x: number, ms: number) => ({
    source: 'fusion',
    transform: { position: { x, y: 0, z: 0 }, scale: 1 },
    observedAt: ms,
    rule: 'kalman-blend',
    inputs: [],
    flowgraphKey: 'fg/main',
    nodeId: 'fuse-1',
  })
  const obs = (source: string, x: number, ms: number) => ({
    source,
    transform: { position: { x, y: 0, z: 0 }, scale: 1 },
    observedAt: ms,
    calibrationRev: 'cal-1',
  })
  const absent = (source: string, ms: number) => ({
    source,
    observedAt: ms,
    calibrationRev: 'cal-1',
  })
  return {
    frameKey: 'frame/drone-a',
    sources: ['optitrack', 'uwb'],
    estimateRule: 'kalman-blend',
    staleAfterMs: 500,
    frames: [
      {
        offsetNs: 0n,
        observations: [obs('optitrack', 0, 0), obs('uwb', 0.1, 0)],
        estimates: [est(0.05, 0)],
      },
      {
        offsetNs: 500_000_000n,
        observations: [obs('optitrack', 1, 500), obs('uwb', 1.1, 500)],
        estimates: [est(1.05, 500)],
      },
      {
        offsetNs: 1_500_000_000n,
        observations: [absent('optitrack', 1500), absent('uwb', 1500)],
        estimates: [est(2.0, 1500)],
      },
      {
        offsetNs: 2_500_000_000n,
        observations: [obs('optitrack', 3, 2500), obs('uwb', 3.1, 2500)],
        estimates: [est(3.05, 2500)],
      },
      {
        offsetNs: 3n * S,
        observations: [obs('optitrack', 4, 3000), obs('uwb', 4.1, 3000)],
        estimates: [est(4.05, 3000)],
      },
    ],
  }
}

describe('R-16 condition gates, live interval loop, and pose gap replay', () => {
  it('labels condition gate holds distinctly for false, stale, and source lost', () => {
    const cases: Array<[GateHoldReason, string]> = [
      [GateHoldReason.CONDITION_FALSE, 'Condition false on safety/door'],
      [GateHoldReason.SIGNAL_STALE, 'Signal stale on safety/door'],
      [GateHoldReason.SOURCE_LOST, 'Source lost on safety/door'],
    ]
    for (const [reason, expected] of cases) {
      const run = runStateFromSnapshot({
        revision: 2n,
        state: TimelineRunState.HOLDING,
        hasGateHold: true,
        holdingSegmentId: 'seg/cond',
        holdingPortName: 'safety/door',
        holdingReason: reason,
        holdingAtNs: 2n * S,
      })
      expect(runLabel(run)).toContain(expected)
      expect(operatorBanner(run).detail).toBe(expected)
    }

    const timeline = gateTimeline()
    render(<TimelineWorkspace timeline={timeline} frames={new FakeFrames()} />)
    const opFlag = document.querySelector('[data-gate="seg/op"]')!
    const condFlag = document.querySelector('[data-gate="seg/cond"]')!
    expect(opFlag.getAttribute('data-gate-mode')).toBe('operator')
    expect(condFlag.getAttribute('data-gate-mode')).toBe('condition')
    expect(condFlag.getAttribute('title')).toContain('safety/door')
  })

  it('loops a selected live interval [1s, 2s] without stopping and draws the loop band', async () => {
    const timeline: Timeline = {
      name: 'Loop show',
      timebase: { fpsNum: 30, fpsDen: 1 },
      safetyBounds: { maxLinearSpeedMps: 2, heartbeatTimeoutMs: 500n },
      segments: [
        { id: 'seg/main', name: 'Main', startNs: 0n, durationNs: 4n * S },
      ],
    }
    const service = new FakeTimelineRunService(timeline, {
      defaultTtlMs: 60_000,
    })
    const frames = new FakeFrames()
    const clock = new PlayheadClock(frames)
    const transport = new TimelineTransport(
      buildTimelineModel(timeline),
      service,
      { holderId: 'op/a', holderName: 'Ana', clock },
    )
    await flush()
    expect(await transport.requestControl()).toBe(true)
    await transport.setLoop(true, S, 2n * S)
    expect(await transport.press('arm')).toBe(true)
    expect(await transport.press('play')).toBe(true)

    // Advance past 2s on both fake service and display clock.
    service.advanceTime(2500)
    frames.advance(2500)
    await flush()

    const run = transport.getRun()
    expect(run.loopEnabled).toBe(true)
    expect(run.phase).toBe('playing')
    expect(run.loopCount).toBeGreaterThanOrEqual(1n)
    expect(clock.time()).toBeGreaterThanOrEqual(Number(S))
    expect(clock.time()).toBeLessThan(Number(2n * S))
    transport.dispose()

    render(
      <TimelineWorkspace
        timeline={timeline}
        runClient={service}
        holderId="op/a"
        holderName="Ana"
        frames={new FakeFrames()}
      />,
    )
    await flush()
    expect(screen.getByTestId('loop-interval')).toBeTruthy()
  })

  it('replays two raw sources and their estimate through a tracking gap without inventing readings', async () => {
    const series = gapPoseSeries()
    const snap = poseReplayAt(series, 1_500_000_000n)!
    expect(snap.inGap).toBe(true)
    expect(snap.estimateLabel).toBe('Estimate (kalman-blend) through tracking gap')
    for (const obs of snap.comparison.observations ?? []) {
      expect(obs.status).toBe(ObservationStatus.ABSENT)
      expect(obs.transform).toBeUndefined()
    }

    const timeline: Timeline = {
      name: 'Replay show',
      timebase: { fpsNum: 30, fpsDen: 1 },
      segments: [
        { id: 'seg/main', name: 'Main', startNs: 0n, durationNs: 3n * S },
      ],
    }
    const service = new FakeTimelineRunService(timeline)
    const frames = new FakeFrames()
    render(
      <TimelineWorkspace
        timeline={timeline}
        runClient={service}
        holderId="op/a"
        holderName="Ana"
        frames={frames}
        poseReplay={series}
      />,
    )
    await flush()
    await service.AcquireControl({ holderId: 'op/a', holderName: 'Ana' })
    await service.SendCommand({
      holderId: 'op/a',
      leaseId: service.snapshot().lease?.leaseId,
      command: 10,
      timelineNs: 1_500_000_000n,
    })
    await flush()

    expect(screen.getByTestId('pose-source-optitrack-0')).toBeTruthy()
    expect(screen.getByTestId('pose-source-optitrack-1')).toBeTruthy()
    expect(screen.getByTestId('pose-source-uwb-0')).toBeTruthy()
    expect(screen.getByTestId('pose-source-uwb-1')).toBeTruthy()
    expect(screen.getByTestId('pose-estimate-curve')).toBeTruthy()
    expect(screen.getByTestId('pose-estimate-label').textContent).toBe(
      'Estimate (kalman-blend) through tracking gap',
    )
    expect(screen.getByTestId('pose-readout-optitrack').textContent).toContain(
      'No reading',
    )
    expect(screen.getByTestId('pose-readout-uwb').textContent).toContain(
      'No reading',
    )
  })

  it('stops at an in-loop gate instead of wrapping past it, and wraps when a gate sits at loopEndNs', async () => {
    // Direct PlayheadClock check: a large frame jump past loop.endNs must stop
    // at an in-loop limit instead of wrapping past it.
    const directFrames = new FakeFrames()
    const directClock = new PlayheadClock(directFrames)
    let reached = 0
    directClock.setLoop({ startNs: S, endNs: 2n * S })
    directClock.setLimit(1_500_000_000, () => {
      reached += 1
    })
    directClock.play()
    directFrames.advance(2500)
    expect(directClock.time()).toBe(1_500_000_000)
    expect(directClock.isRunning()).toBe(false)
    expect(reached).toBe(1)

    // TimelineTransport with an in-loop gate at 1.5s inside loop [1s, 2s):
    // jumping past loopEndNs stops at 1.5s instead of wrapping.
    const inLoopTimeline: Timeline = {
      name: 'In-loop gate show',
      timebase: { fpsNum: 30, fpsDen: 1 },
      safetyBounds: { maxLinearSpeedMps: 2, heartbeatTimeoutMs: 500n },
      segments: [
        { id: 'seg/a', name: 'Intro', startNs: 0n, durationNs: 1_500_000_000n },
        {
          id: 'seg/mid',
          name: 'Mid gate',
          startNs: 1_500_000_000n,
          durationNs: 2_500_000_000n,
          gateMode: SegmentGateMode.WAIT_OPERATOR,
          gateLabel: 'Mid cue',
        },
      ],
    }
    const inLoopSvc = new FakeTimelineRunService(inLoopTimeline, {
      defaultTtlMs: 60_000,
    })
    const inLoopFrames = new FakeFrames()
    const inLoopClock = new PlayheadClock(inLoopFrames)
    const inLoopTransport = new TimelineTransport(
      buildTimelineModel(inLoopTimeline),
      inLoopSvc,
      { holderId: 'op/a', holderName: 'Ana', clock: inLoopClock },
    )
    await flush()
    expect(await inLoopTransport.requestControl()).toBe(true)
    await inLoopTransport.setLoop(true, S, 2n * S)
    expect(await inLoopTransport.press('arm')).toBe(true)
    expect(await inLoopTransport.press('play')).toBe(true)

    inLoopFrames.advance(2500)
    expect(inLoopClock.time()).toBe(1_500_000_000)
    expect(inLoopClock.isRunning()).toBe(false)
    inLoopTransport.dispose()

    // TimelineTransport with a gate sitting at loopEndNs (2s) for loop [1s, 2s):
    // both runner and PlayheadClock treat [startNs, endNs) half-open and wrap.
    const boundaryTimeline: Timeline = {
      name: 'Boundary gate show',
      timebase: { fpsNum: 30, fpsDen: 1 },
      safetyBounds: { maxLinearSpeedMps: 2, heartbeatTimeoutMs: 500n },
      segments: [
        { id: 'seg/a', name: 'Loop body', startNs: 0n, durationNs: 2n * S },
        {
          id: 'seg/end',
          name: 'After loop',
          startNs: 2n * S,
          durationNs: 2n * S,
          gateMode: SegmentGateMode.WAIT_OPERATOR,
          gateLabel: 'After loop',
        },
      ],
    }
    const boundarySvc = new FakeTimelineRunService(boundaryTimeline, {
      defaultTtlMs: 60_000,
    })
    const boundaryFrames = new FakeFrames()
    const boundaryClock = new PlayheadClock(boundaryFrames)
    const boundaryTransport = new TimelineTransport(
      buildTimelineModel(boundaryTimeline),
      boundarySvc,
      { holderId: 'op/a', holderName: 'Ana', clock: boundaryClock },
    )
    await flush()
    expect(await boundaryTransport.requestControl()).toBe(true)
    await boundaryTransport.setLoop(true, S, 2n * S)
    expect(await boundaryTransport.press('arm')).toBe(true)
    expect(await boundaryTransport.press('play')).toBe(true)

    boundarySvc.advanceTime(2500)
    boundaryFrames.advance(2500)
    await flush()
    expect(boundaryTransport.getRun().phase).toBe('playing')
    expect(boundaryTransport.getRun().loopCount).toBeGreaterThanOrEqual(1n)
    expect(boundaryClock.isRunning()).toBe(true)
    expect(boundaryClock.time()).toBeGreaterThanOrEqual(Number(S))
    expect(boundaryClock.time()).toBeLessThan(Number(2n * S))
    boundaryTransport.dispose()
  })

  it('detects tracking gaps in poseReplayAt when a missing source is omitted from observations', () => {
    const base = gapPoseSeries()
    const series: PoseReplaySeries = {
      ...base,
      frames: [
        base.frames[0]!,
        {
          offsetNs: 1_500_000_000n,
          observations: [],
          estimates: base.frames[2]!.estimates,
        },
        {
          offsetNs: 2_000_000_000n,
          observations: [
            {
              source: 'optitrack',
              transform: { position: { x: 2.5, y: 0, z: 0 }, scale: 1 },
              observedAt: 2000,
              calibrationRev: 'cal-1',
            },
          ],
          estimates: base.frames[2]!.estimates,
        },
        base.frames[3]!,
      ],
    }

    const emptyGap = poseReplayAt(series, 1_500_000_000n)!
    expect(emptyGap.inGap).toBe(true)
    expect(emptyGap.estimateLabel).toBe(
      'Estimate (kalman-blend) through tracking gap',
    )

    const partialGap = poseReplayAt(series, 2_000_000_000n)!
    expect(partialGap.inGap).toBe(true)
    expect(partialGap.estimateLabel).toBe(
      'Estimate (kalman-blend) through tracking gap',
    )

    const observed = poseReplayAt(series, 0n)!
    expect(observed.inGap).toBe(false)
    expect(observed.estimateLabel).toBe('Estimate (kalman-blend)')
  })
})
