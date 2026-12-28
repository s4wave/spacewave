import { describe, expect, it } from 'vitest'

import { OutputReportStatus } from '@s4wave/sdk/timeline/runner/runner.pb.js'

import { FakeFrames } from './fake-frames.js'
import { FakeTimelineRunService } from './fake-run-service.js'
import { PlayheadClock } from './playhead-clock.js'
import { sampleTimeline } from './sample-timeline.js'
import { buildTimelineModel } from './timeline-model.js'
import {
  TimelineTransport,
  type LeaseTimerHandle,
  type LeaseTimerScheduler,
} from './timeline-transport.js'

// flush waits for pending microtasks so WatchRunState streams deliver updates.
async function flush() {
  await new Promise((resolve) => setTimeout(resolve, 0))
}

// connect creates a TimelineTransport watching service as holderId/holderName.
function connect(
  service: FakeTimelineRunService,
  model: ReturnType<typeof buildTimelineModel>,
  holderId: string,
  holderName: string,
) {
  const frames = new FakeFrames()
  const transport = new TimelineTransport(model, service, {
    holderId,
    holderName,
    clock: new PlayheadClock(frames),
  })
  return { frames, transport, clock: transport.clock }
}

describe('PlayheadClock', () => {
  it('advances only while playing and stops at its limit once', () => {
    const frames = new FakeFrames()
    const clock = new PlayheadClock(frames)
    let ticks = 0
    let reached = 0
    clock.subscribeTicks(() => ticks++)

    clock.play()
    frames.advance(250)
    expect(clock.time()).toBe(250e6)

    clock.pause()
    frames.advance(1000)
    expect(clock.time()).toBe(250e6)
    expect(frames.waiting()).toBe(0)

    clock.setLimit(400e6, () => reached++)
    clock.play()
    frames.advance(500)
    expect(clock.time()).toBe(400e6)
    expect(clock.isRunning()).toBe(false)
    expect(reached).toBe(1)
    frames.advance(500)
    expect(reached).toBe(1)
    expect(ticks).toBeGreaterThan(3)
  })
})

describe('TimelineTransport watching service-owned TimelineRunService', () => {
  it('keeps the run alive across viewer disconnects and shares state across viewers', async () => {
    const tl = sampleTimeline()
    const model = buildTimelineModel(tl)
    const service = new FakeTimelineRunService(tl, { defaultTtlMs: 30_000 })

    // Viewer 1 (Ana) acquires control, arms, plays, and then closes her tab.
    const ana = connect(service, model, 'op/ana', 'Ana')
    await flush()
    expect(await ana.transport.requestControl()).toBe(true)
    expect(await ana.transport.press('arm')).toBe(true)
    expect(await ana.transport.press('play')).toBe(true)
    expect(ana.transport.getRun().phase).toBe('playing')
    ana.transport.dispose()

    // Service advances 2s with zero tabs open, then Viewer 2 (Ben) opens the Timeline.
    service.advanceTime(2_000)
    const ben = connect(service, model, 'op/ben', 'Ben')
    await flush()
    expect(ben.transport.getRun().phase).toBe('playing')
    expect(ben.transport.getRun().actuatorsMoving).toBe(true)
    expect(ben.transport.getRun().lease.holderName).toBe('Ana')
    expect(ben.clock.time()).toBe(2e9)

    // Service hits the WAIT_OPERATOR gate at 4s and pushes HOLDING to Ben.
    service.advanceTime(2_500)
    await flush()
    expect(ben.transport.getRun().phase).toBe('holding')
    expect(ben.transport.getRun().gate?.label).toBe('Cue dancers')
    expect(ben.clock.time()).toBe(4e9)
    ben.transport.dispose()
  })

  it('shows the current lease holder to a second person and refuses takeover or commands', async () => {
    const tl = sampleTimeline()
    const model = buildTimelineModel(tl)
    const service = new FakeTimelineRunService(tl)
    const ana = connect(service, model, 'op/ana', 'Ana')
    const ben = connect(service, model, 'op/ben', 'Ben')
    await flush()

    expect(await ana.transport.requestControl()).toBe(true)
    await flush()
    expect(ben.transport.getRun().lease.holderName).toBe('Ana')

    // Ben tries to request control and to arm; both are refused naming Ana.
    expect(await ben.transport.requestControl()).toBe(false)
    expect(ben.transport.getNotice()).toBe('control is held by Ana')
    expect(await ben.transport.press('arm')).toBe(false)
    expect(ben.transport.getNotice()).toBe('control is held by Ana')
    expect(ben.transport.getRun().phase).toBe('stopped')

    ana.transport.dispose()
    ben.transport.dispose()
  })

  it('stops commands on lost lease and marks outputs unknown until they report', async () => {
    const tl = sampleTimeline()
    const model = buildTimelineModel(tl)
    const service = new FakeTimelineRunService(tl, { defaultTtlMs: 5_000 })
    const ana = connect(service, model, 'op/ana', 'Ana')
    await flush()

    expect(await ana.transport.requestControl()).toBe(true)
    expect(await ana.transport.press('arm')).toBe(true)
    expect(await ana.transport.press('play')).toBe(true)
    expect(ana.transport.getRun().actuatorsMoving).toBe(true)

    // Let Ana's lease expire without renewal.
    service.advanceTime(6_000)
    await flush()
    const lost = ana.transport.getRun()
    expect(lost.phase).toBe('stopped')
    expect(lost.actuatorsMoving).toBe(false)
    expect(lost.lease.status).toBe('lost')
    expect(lost.outputsKnown).toBe(false)
    expect(lost.outputs.every((o) => o.status === 'unknown')).toBe(true)

    // Subsequent commands are refused while lease is lost.
    expect(await ana.transport.press('arm')).toBe(false)
    expect(await ana.transport.requestControl()).toBe(true)
    expect(await ana.transport.press('arm')).toBe(false)

    // Once all tracked outputs report STOPPED, arming succeeds again.
    for (const out of lost.outputs) {
      await service.ReportOutput({
        outputId: out.outputId,
        status: OutputReportStatus.STOPPED,
        detail: 'Safe',
      })
    }
    await flush()
    expect(ana.transport.getRun().outputsKnown).toBe(true)
    expect(await ana.transport.press('arm')).toBe(true)
    expect(ana.transport.getRun().phase).toBe('armed')
    ana.transport.dispose()
  })
})

// FakeLeaseTimers captures one-shot lease renewal deadlines for deterministic tests.
class FakeLeaseTimers implements LeaseTimerScheduler {
  nowMs = 1_700_000_000_000
  private nextId = 1
  private readonly pending = new Map<
    number,
    { atMs: number; callback: () => void }
  >()

  now(): number {
    return this.nowMs
  }

  setTimeout(callback: () => void, delayMs: number): LeaseTimerHandle {
    const id = this.nextId++
    this.pending.set(id, { atMs: this.nowMs + delayMs, callback })
    return id as unknown as LeaseTimerHandle
  }

  clearTimeout(handle: LeaseTimerHandle): void {
    this.pending.delete(handle as unknown as number)
  }

  pendingCount(): number {
    return this.pending.size
  }

  nextDelayMs(): number | null {
    let earliest: number | null = null
    for (const entry of this.pending.values()) {
      const delay = entry.atMs - this.nowMs
      if (earliest === null || delay < earliest) earliest = delay
    }
    return earliest
  }

  fireNext(): boolean {
    let bestId: number | null = null
    let bestAt = Infinity
    for (const [id, entry] of this.pending.entries()) {
      if (entry.atMs < bestAt) {
        bestAt = entry.atMs
        bestId = id
      }
    }
    if (bestId === null) return false
    const entry = this.pending.get(bestId)!
    this.pending.delete(bestId)
    this.nowMs = Math.max(this.nowMs, entry.atMs)
    entry.callback()
    return true
  }
}

describe('TimelineTransport one-shot control lease renewal', () => {
  it('renews the active lease before expiry and cancels on release, loss, or dispose', async () => {
    const tl = sampleTimeline()
    const model = buildTimelineModel(tl)
    const service = new FakeTimelineRunService(tl, { defaultTtlMs: 10_000 })
    const leaseTimers = new FakeLeaseTimers()
    const frames = new FakeFrames()
    const transport = new TimelineTransport(model, service, {
      holderId: 'op/ana',
      holderName: 'Ana',
      clock: new PlayheadClock(frames),
      leaseTimers,
    })
    await flush()

    // No renewal timer is armed before acquiring control.
    expect(leaseTimers.pendingCount()).toBe(0)
    expect(await transport.requestControl()).toBe(true)
    const initialExpiry = transport.getRun().lease.expiresAtUnixMs
    expect(leaseTimers.pendingCount()).toBe(1)
    expect(leaseTimers.nextDelayMs()).toBe(5_000)

    // Advancing halfway and firing the one-shot timer renews the lease past its original expiry.
    service.advanceTime(5_000)
    expect(leaseTimers.fireNext()).toBe(true)
    await flush()
    expect(transport.getRun().lease.status).toBe('held')
    expect(transport.getRun().lease.expiresAtUnixMs).toBeGreaterThan(
      initialExpiry,
    )
    expect(leaseTimers.pendingCount()).toBe(1)

    // Releasing control cancels the pending renewal timer immediately.
    expect(await transport.releaseControl()).toBe(true)
    await flush()
    expect(leaseTimers.pendingCount()).toBe(0)

    // Re-acquiring and losing the lease on the service also cancels the timer.
    expect(await transport.requestControl()).toBe(true)
    expect(leaseTimers.pendingCount()).toBe(1)
    service.advanceTime(12_000)
    await flush()
    expect(transport.getRun().lease.status).toBe('lost')
    expect(leaseTimers.pendingCount()).toBe(0)

    // Re-acquiring and disposing cancels the timer with no stray renewals.
    expect(await transport.requestControl()).toBe(true)
    expect(leaseTimers.pendingCount()).toBe(1)
    transport.dispose()
    expect(leaseTimers.pendingCount()).toBe(0)
  })
})

describe('Iterations 3, 4, and 5 via TimelineTransport', () => {
  it('keeps scrubbing, looping, editing, simulation, and replay from reaching outputs and sends live only to named outputs', async () => {
    const tl = sampleTimeline()
    const model = buildTimelineModel(tl)
    const calls = { droneA: 0, lights: 0, pyro: 0 }
    const service = new FakeTimelineRunService(tl, {
      defaultTtlMs: 30_000,
      outputSinks: {
        'trk/drone': {
          onLiveCommand: () => {
            calls.droneA++
          },
          onStop: () => {
            calls.droneA++
            return { confirmed: true }
          },
        },
        'trk/lights': {
          onLiveCommand: () => {
            calls.lights++
          },
          onStop: () => {
            calls.lights++
            return { confirmed: true }
          },
        },
        'trk/spare': {
          onLiveCommand: () => {
            calls.pyro++
          },
          onStop: () => {
            calls.pyro++
            return { confirmed: true }
          },
        },
      },
    })
    const ana = connect(service, model, 'op/ana', 'Ana')
    await flush()
    expect(await ana.transport.requestControl()).toBe(true)

    // Scrub, edit, set loop, simulate, replay, and stop: zero output calls.
    expect(await ana.transport.seek(1.5e9)).toBe(true)
    service.updateTimeline({ ...tl, name: 'Edited Show' })
    expect(await ana.transport.setLoop(true, 1e9, 3e9)).toBe(true)
    expect(await ana.transport.press('simulate')).toBe(true)
    service.advanceTime(4_500)
    await flush()
    expect(ana.transport.getRun().timelineNs).toBe(1.5e9)

    expect(
      await ana.transport.startReplay(3.5e9, { startNs: 3e9, endNs: 6e9 }),
    ).toBe(true)
    expect(ana.transport.getRun().replayMode).toBe(true)
    service.advanceTime(3_000)
    await flush()
    expect(await ana.transport.seek(4e9)).toBe(true)
    expect(await ana.transport.press('stop')).toBe(true)
    expect(calls).toEqual({ droneA: 0, lights: 0, pyro: 0 })

    // Armed run naming only track/drone-a reaches only track/drone-a.
    expect(await ana.transport.armOutputs(['trk/drone'])).toBe(true)
    expect(await ana.transport.press('play')).toBe(true)
    expect(await ana.transport.press('stop')).toBe(true)
    expect(calls.droneA).toBe(3)
    expect(calls.lights).toBe(0)
    expect(calls.pyro).toBe(0)
    ana.transport.dispose()
  })

  it('shows one stopped and one unknown on silent stop and refuses rearm until readiness is checked', async () => {
    const tl = sampleTimeline()
    const model = buildTimelineModel(tl)
    let lightsReady = false
    const service = new FakeTimelineRunService(tl, {
      defaultTtlMs: 30_000,
      outputSinks: {
        'trk/drone': {
          onStop: () => ({ confirmed: true, detail: 'Motors stopped' }),
          onCheckReadiness: () => ({ confirmed: true, detail: 'Ready' }),
        },
        'trk/lights': {
          onStop: () => ({ confirmed: false }),
          onCheckReadiness: () => ({ confirmed: lightsReady }),
        },
      },
    })
    const ana = connect(service, model, 'op/ana', 'Ana')
    await flush()
    expect(await ana.transport.requestControl()).toBe(true)
    expect(await ana.transport.armOutputs(['trk/drone', 'trk/lights'])).toBe(
      true,
    )
    expect(await ana.transport.press('play')).toBe(true)
    expect(await ana.transport.press('stop')).toBe(true)

    const afterStop = ana.transport.getRun()
    expect(afterStop.phase).toBe('stopped')
    expect(afterStop.outputsKnown).toBe(false)
    expect(afterStop.readinessRequired).toBe(true)
    const statusById = Object.fromEntries(
      afterStop.outputs.map((o) => [o.outputId, o.status]),
    )
    expect(statusById['trk/drone']).toBe('stopped')
    expect(statusById['trk/lights']).toBe('unknown')

    // Rearming is refused while readiness has not passed.
    expect(await ana.transport.armOutputs(['trk/drone', 'trk/lights'])).toBe(
      false,
    )
    expect(await ana.transport.checkReadiness()).toBe(false)

    // Once the silent output recovers and readiness is checked again, rearming succeeds.
    lightsReady = true
    expect(await ana.transport.armOutputs(['trk/drone', 'trk/lights'])).toBe(
      false,
    )
    expect(await ana.transport.checkReadiness()).toBe(true)
    expect(await ana.transport.armOutputs(['trk/drone', 'trk/lights'])).toBe(
      true,
    )
    expect(ana.transport.getRun().phase).toBe('armed')
    ana.transport.dispose()
  })

  it('preserves a hold across daemon restart and disarms a live run on restart', async () => {
    const tl = sampleTimeline()
    const model = buildTimelineModel(tl)
    const service = new FakeTimelineRunService(tl, { defaultTtlMs: 30_000 })
    const ana = connect(service, model, 'op/ana', 'Ana')
    await flush()
    expect(await ana.transport.requestControl()).toBe(true)
    expect(await ana.transport.press('arm')).toBe(true)
    expect(await ana.transport.press('play')).toBe(true)

    // Hit WAIT_OPERATOR gate at 4s, then restart daemon during HOLDING.
    service.advanceTime(4_500)
    await flush()
    expect(ana.transport.getRun().phase).toBe('holding')
    service.restart()
    await flush()
    expect(ana.transport.getRun().phase).toBe('holding')
    expect(ana.transport.getRun().gate?.segmentId).toBe('seg/dancers')
    expect(ana.transport.getRun().actuatorsMoving).toBe(false)

    // Acquire control, resume to RUNNING, then restart daemon during RUNNING.
    expect(await ana.transport.requestControl()).toBe(true)
    expect(await ana.transport.press('go')).toBe(true)
    expect(ana.transport.getRun().phase).toBe('playing')
    service.restart()
    await flush()
    expect(ana.transport.getRun().phase).toBe('stopped')
    expect(ana.transport.getRun().boundsLoaded).toBe(false)
    expect(ana.transport.getRun().actuatorsMoving).toBe(false)
    expect(ana.transport.getRun().readinessRequired).toBe(true)
    ana.transport.dispose()
  })
})
