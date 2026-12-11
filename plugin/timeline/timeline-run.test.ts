import { describe, expect, it } from 'vitest'

import {
  checkRunInvariants,
  initialRun,
  isClockRunning,
  operatorBanner,
  operatorPrimary,
  pressEvent,
  reduceRun,
  transportPresses,
  type GateHold,
  type RunEvent,
  type RunPhase,
  type RunState,
} from './timeline-run.js'

// Tla is TimelineRun.tla's state: its five variables.
type Tla = Pick<
  RunState,
  | 'phase'
  | 'boundsLoaded'
  | 'safetyVerified'
  | 'actuatorsMoving'
  | 'estopLatched'
>

// tlaOf projects a viewer run state onto the specification's variables.
function tlaOf(run: RunState): Tla {
  const { phase, boundsLoaded, safetyVerified, actuatorsMoving, estopLatched } =
    run
  return { phase, boundsLoaded, safetyVerified, actuatorsMoving, estopLatched }
}

// tlaNext transcribes TimelineRun.tla's actions: the successor of s under the
// named action, or null when its enabling condition fails.
function tlaNext(s: Tla, action: RunEvent['type']): Tla | null {
  const guard = s.boundsLoaded && s.safetyVerified && !s.estopLatched
  const live = ['armed', 'playing', 'holding'].includes(s.phase)
  const to = (phase: RunPhase, more: Partial<Tla> = {}): Tla => ({
    ...s,
    phase,
    actuatorsMoving: false,
    ...more,
  })
  switch (action) {
    case 'StartSimulate':
      return s.phase === 'stopped'
        ? to('simulate', { safetyVerified: true })
        : null
    case 'StopSimulate':
      return s.phase === 'simulate' ? to('stopped') : null
    case 'ArmTimeline':
      return s.phase === 'stopped' && !s.estopLatched
        ? to('armed', { boundsLoaded: true, safetyVerified: true })
        : null
    case 'DisarmTimeline':
      return s.phase === 'armed' ? to('stopped') : null
    case 'CallGo':
      return s.phase === 'armed' && guard
        ? to('playing', { actuatorsMoving: true })
        : null
    case 'HitGate':
      return s.phase === 'playing' ? to('holding') : null
    case 'ReleaseGate':
      return s.phase === 'holding' && guard
        ? to('playing', { actuatorsMoving: true })
        : null
    case 'FinishRun':
      return s.phase === 'playing' || s.phase === 'holding'
        ? to('stopped')
        : null
    case 'TriggerEstop':
      return live ? to('estop', { estopLatched: true }) : null
    case 'ClearEstop':
      return s.phase === 'estop' ? to('stopped', { estopLatched: false }) : null
  }
}

// gate is a WAIT_OPERATOR gate the run can hold at.
const gate: GateHold = { segmentId: 'seg/b', label: 'Cue dancers', atNs: 5e9 }

// events is one of every action the viewer dispatches.
const events: RunEvent[] = [
  { type: 'StartSimulate' },
  { type: 'StopSimulate' },
  { type: 'ArmTimeline' },
  { type: 'DisarmTimeline' },
  { type: 'CallGo' },
  { type: 'HitGate', gate },
  { type: 'ReleaseGate' },
  { type: 'FinishRun' },
  { type: 'TriggerEstop', reason: 'test' },
  { type: 'ClearEstop' },
]

// keyOf identifies a run state by its specification variables and whether a
// gate holds, which bounds the search: released only grows the history.
function keyOf(run: RunState): string {
  return JSON.stringify([tlaOf(run), !!run.gate])
}

// explore returns every run state reachable from initialRun under events.
function explore(): RunState[] {
  const seen = new Map<string, RunState>([[keyOf(initialRun), initialRun]])
  const queue = [initialRun]
  for (let run = queue.shift(); run; run = queue.shift()) {
    for (const event of events) {
      const next = reduceRun(run, event)
      if (!seen.has(keyOf(next))) {
        seen.set(keyOf(next), next)
        queue.push(next)
      }
    }
  }
  return [...seen.values()]
}

// exploreTla returns every TimelineRun.tla state reachable from Init.
function exploreTla(): Tla[] {
  const init = tlaOf(initialRun)
  const seen = new Map<string, Tla>([[JSON.stringify(init), init]])
  const queue = [init]
  for (let s = queue.shift(); s; s = queue.shift()) {
    for (const event of events) {
      const next = tlaNext(s, event.type)
      if (next && !seen.has(JSON.stringify(next))) {
        seen.set(JSON.stringify(next), next)
        queue.push(next)
      }
    }
  }
  return [...seen.values()]
}

describe('reduceRun', () => {
  const reachable = explore()

  it('starts in TimelineRun.tla Init', () => {
    expect(tlaOf(initialRun)).toEqual({
      phase: 'stopped',
      boundsLoaded: false,
      safetyVerified: false,
      actuatorsMoving: false,
      estopLatched: false,
    })
  })

  it('keeps every TimelineRun.tla invariant in every reachable state', () => {
    for (const run of reachable) {
      expect(checkRunInvariants(run), keyOf(run)).toEqual([])
    }
  })

  it('takes each TLA action exactly when its guard holds, with its effect', () => {
    for (const run of reachable) {
      for (const event of events) {
        const next = reduceRun(run, event)
        const want = tlaNext(tlaOf(run), event.type)

        // A simulation pausing at or leaving a gate is a stutter step of the
        // specification's simulate phase: only the viewer's gate changes.
        const simGate =
          run.phase === 'simulate' &&
          (event.type === 'HitGate' || event.type === 'ReleaseGate')
        if (simGate) {
          expect(tlaOf(next)).toEqual(tlaOf(run))
          continue
        }

        // Otherwise the reducer refuses or applies the action as specified.
        const where = `${event.type} from ${keyOf(run)}`
        if (!want) expect(next, where).toBe(run)
        else expect(tlaOf(next), where).toEqual(want)
      }
    }
  })

  it('reaches every state TimelineRun.tla reaches, and only those', () => {
    const ours = new Set(reachable.map((run) => JSON.stringify(tlaOf(run))))
    const spec = new Set(exploreTla().map((s) => JSON.stringify(s)))
    expect([...ours].sort()).toEqual([...spec].sort())
  })

  it('holds a live run at a gate and releases it on GO once', () => {
    let run = reduceRun(initialRun, { type: 'ArmTimeline' })
    run = reduceRun(run, { type: 'CallGo' })
    expect(run.actuatorsMoving).toBe(true)

    run = reduceRun(run, { type: 'HitGate', gate })
    expect(run.phase).toBe('holding')
    expect(run.gate).toEqual(gate)
    expect(run.actuatorsMoving).toBe(false)
    expect(isClockRunning(run)).toBe(false)

    run = reduceRun(run, { type: 'ReleaseGate' })
    expect(run.phase).toBe('playing')
    expect(run.gate).toBeNull()
    expect(run.released).toEqual(['seg/b'])
    expect(run.actuatorsMoving).toBe(true)
  })

  it('pauses a simulation at a gate without moving actuators', () => {
    let run = reduceRun(initialRun, { type: 'StartSimulate' })
    expect(isClockRunning(run)).toBe(true)

    run = reduceRun(run, { type: 'HitGate', gate })
    expect(run.phase).toBe('simulate')
    expect(run.gate).toEqual(gate)
    expect(run.actuatorsMoving).toBe(false)
    expect(isClockRunning(run)).toBe(false)
    expect(transportPresses(run)).toEqual(['go', 'stop'])

    run = reduceRun(run, { type: 'ReleaseGate' })
    expect(run.gate).toBeNull()
    expect(run.released).toEqual(['seg/b'])
    expect(isClockRunning(run)).toBe(true)
  })

  it('latches E-stop until cleared, refusing Arm meanwhile', () => {
    let run = reduceRun(initialRun, { type: 'ArmTimeline' })
    run = reduceRun(run, { type: 'CallGo' })
    run = reduceRun(run, { type: 'TriggerEstop', reason: 'Fence breach' })
    expect(run.phase).toBe('estop')
    expect(run.estopLatched).toBe(true)
    expect(run.actuatorsMoving).toBe(false)
    expect(run.estopReason).toBe('Fence breach')
    expect(transportPresses(run)).toEqual(['clear'])
    expect(reduceRun(run, { type: 'ArmTimeline' })).toBe(run)
    expect(reduceRun(run, { type: 'CallGo' })).toBe(run)

    run = reduceRun(run, { type: 'ClearEstop' })
    expect(run.phase).toBe('stopped')
    expect(run.estopLatched).toBe(false)
    expect(run.estopReason).toBe('')
  })

  it('refuses E-stop outside a live run', () => {
    const sim = reduceRun(initialRun, { type: 'StartSimulate' })
    expect(reduceRun(initialRun, { type: 'TriggerEstop', reason: 'x' })).toBe(
      initialRun,
    )
    expect(reduceRun(sim, { type: 'TriggerEstop', reason: 'x' })).toBe(sim)
  })
})

describe('transportPresses', () => {
  it('shows only presses whose action the state accepts', () => {
    for (const run of explore()) {
      for (const press of transportPresses(run)) {
        const event = pressEvent(run, press, 1e9)
        expect(event, press).not.toBeNull()
        expect(reduceRun(run, event!), `${press} in ${keyOf(run)}`).not.toBe(
          run,
        )
      }
    }
  })

  it('offers E-stop in every live phase and nowhere else', () => {
    for (const run of explore()) {
      const live = ['armed', 'playing', 'holding'].includes(run.phase)
      expect(transportPresses(run).includes('estop'), run.phase).toBe(live)
    }
  })

  it('turns a Hold press into an operator gate at the playhead', () => {
    let run = reduceRun(initialRun, { type: 'ArmTimeline' })
    run = reduceRun(run, { type: 'CallGo' })
    const event = pressEvent(run, 'hold', 3e9)
    expect(event).toEqual({
      type: 'HitGate',
      gate: { segmentId: '', label: 'Operator hold', atNs: 3e9 },
    })

    run = reduceRun(reduceRun(run, event!), { type: 'ReleaseGate' })
    expect(run.released).toEqual([])
  })
})

describe('operator console', () => {
  it('offers one primary press per state, always one the state accepts', () => {
    for (const run of explore()) {
      const primary = operatorPrimary(run)
      if (run.phase === 'estop') {
        expect(primary, keyOf(run)).toBeNull()
        continue
      }
      expect(primary, keyOf(run)).not.toBeNull()
      expect(transportPresses(run), keyOf(run)).toContain(primary)
    }
  })

  it('names the live-show cue of every phase', () => {
    // Walk STANDBY, READY, RUNNING, HOLDING AT GATE, and E-STOP LATCHED,
    // reading the banner and the primary press at each step.
    const seen: [string, string | null][] = []
    let run = initialRun
    const look = () => {
      seen.push([operatorBanner(run).title, operatorPrimary(run)])
    }
    look()
    run = reduceRun(run, { type: 'ArmTimeline' })
    look()
    run = reduceRun(run, { type: 'CallGo' })
    look()
    run = reduceRun(run, { type: 'HitGate', gate })
    look()
    run = reduceRun(run, { type: 'TriggerEstop', reason: 'Fence breach' })
    look()

    // Each cue offers the press that moves the show on.
    expect(seen).toEqual([
      ['STANDBY', 'arm'],
      ['READY', 'play'],
      ['RUNNING', 'hold'],
      ['HOLDING AT GATE', 'go'],
      ['E-STOP LATCHED', null],
    ])
    expect(operatorBanner(run).detail).toBe('Fence breach')
  })

  it('rehearses gates under SIMULATE without a READY or RUNNING cue', () => {
    let run = reduceRun(initialRun, { type: 'StartSimulate' })
    expect(operatorBanner(run).cue).toBe('SIMULATE')
    expect(operatorPrimary(run)).toBe('hold')

    run = reduceRun(run, { type: 'HitGate', gate })
    expect(operatorBanner(run)).toEqual({
      cue: 'SIMULATE',
      title: 'SIMULATE',
      detail: 'Rehearsal waiting: Cue dancers',
    })
    expect(operatorPrimary(run)).toBe('go')
  })
})
