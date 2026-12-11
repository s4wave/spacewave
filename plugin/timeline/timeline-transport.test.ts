import { describe, expect, it } from 'vitest'

import { FakeFrames } from './fake-frames.js'
import { PlayheadClock } from './playhead-clock.js'
import { sampleTimeline } from './sample-timeline.js'
import { buildTimelineModel } from './timeline-model.js'
import { TimelineTransport } from './timeline-transport.js'

// start returns a transport over the sample Timeline on fake frames.
function start() {
  const frames = new FakeFrames()
  const transport = new TimelineTransport(
    buildTimelineModel(sampleTimeline()),
    new PlayheadClock(frames),
  )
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

  it('seeks without changing whether it runs', () => {
    const frames = new FakeFrames()
    const clock = new PlayheadClock(frames)
    clock.seek(-5)
    expect(clock.time()).toBe(0)
    clock.play()
    clock.seek(2e9)
    frames.advance(100)
    expect(clock.time()).toBe(2.1e9)
  })
})

describe('TimelineTransport', () => {
  it('runs live, holds at each gate, and finishes on its own', () => {
    const { frames, transport, clock } = start()
    let changes = 0
    transport.subscribe(() => changes++)

    // Arm and play from zero.
    expect(transport.press('arm')).toBe(true)
    expect(transport.press('play')).toBe(true)
    expect(transport.getRun().phase).toBe('playing')

    // Frames between gates move the playhead without a state change.
    const before = changes
    frames.advance(1000)
    frames.advance(1000)
    expect(changes).toBe(before)
    expect(clock.time()).toBe(2e9)

    // The first gate holds the run exactly at its segment start.
    frames.advance(3000)
    expect(transport.getRun().phase).toBe('holding')
    expect(transport.getRun().gate?.label).toBe('Cue dancers')
    expect(clock.time()).toBe(4e9)
    frames.advance(1000)
    expect(clock.time()).toBe(4e9)

    // GO releases it and the run plays on to the next gate.
    expect(transport.press('go')).toBe(true)
    expect(transport.getRun().actuatorsMoving).toBe(true)
    frames.advance(0)
    frames.advance(7000)
    expect(transport.getRun().gate?.segmentId).toBe('seg/finale')
    expect(clock.time()).toBe(10e9)

    // After the last gate the run finishes at the end and rewinds.
    transport.press('go')
    frames.advance(0)
    frames.advance(5000)
    expect(transport.getRun().phase).toBe('stopped')
    expect(transport.getRun().actuatorsMoving).toBe(false)
    expect(clock.time()).toBe(0)
  })

  it('rehearses gates in a simulation without moving actuators', () => {
    const { frames, transport, clock } = start()
    transport.press('simulate')
    frames.advance(0)
    frames.advance(5000)
    expect(transport.getRun().phase).toBe('simulate')
    expect(transport.getRun().gate?.segmentId).toBe('seg/dancers')
    expect(transport.getRun().actuatorsMoving).toBe(false)
    expect(clock.time()).toBe(4e9)

    transport.press('go')
    frames.advance(0)
    frames.advance(1000)
    expect(clock.time()).toBe(5e9)
    expect(transport.getRun().gate).toBeNull()

    transport.press('stop')
    expect(transport.getRun().phase).toBe('stopped')
    expect(clock.time()).toBe(0)
  })

  it('freezes the playhead on E-stop and restarts from zero after clear', () => {
    const { frames, transport, clock } = start()
    transport.press('arm')
    transport.press('play')
    frames.advance(0)
    frames.advance(1500)

    expect(transport.press('estop')).toBe(true)
    expect(transport.getRun().phase).toBe('estop')
    expect(transport.getRun().estopLatched).toBe(true)
    frames.advance(1000)
    expect(clock.time()).toBe(1.5e9)
    expect(frames.waiting()).toBe(0)

    // Nothing but clear works while latched.
    expect(transport.press('arm')).toBe(false)
    expect(transport.press('play')).toBe(false)
    expect(transport.press('clear')).toBe(true)
    expect(transport.getRun().phase).toBe('stopped')
    expect(clock.time()).toBe(0)
  })

  it('holds where the operator presses Hold and resumes on GO', () => {
    const { frames, transport, clock } = start()
    transport.press('arm')
    transport.press('play')
    frames.advance(0)
    frames.advance(1000)
    transport.press('hold')
    expect(transport.getRun().gate).toEqual({
      segmentId: '',
      label: 'Operator hold',
      atNs: 1e9,
    })
    frames.advance(1000)
    expect(clock.time()).toBe(1e9)

    transport.press('go')
    frames.advance(0)
    frames.advance(5000)
    expect(transport.getRun().gate?.segmentId).toBe('seg/dancers')
  })

  it('scrubs only while stopped or simulating', () => {
    const { transport, clock } = start()
    expect(transport.seek(3e9)).toBe(true)
    expect(clock.time()).toBe(3e9)
    expect(transport.seek(99e9)).toBe(true)
    expect(clock.time()).toBe(12e9)

    transport.press('arm')
    expect(transport.seek(1e9)).toBe(false)
    expect(clock.time()).toBe(0)
  })
})
