// The Timeline run lifecycle, as TimelineRun.tla names it. The five TLA
// variables are the first five fields of RunState, and each RunEvent is one
// TLA action with the same name. The viewer adds the operator gate it holds at
// and the gates this run released, which the specification abstracts away.

// RunPhase is TimelineRun.tla's phase.
export type RunPhase =
  | 'stopped'
  | 'simulate'
  | 'armed'
  | 'playing'
  | 'holding'
  | 'estop'

// RUN_PHASES lists every RunPhase in the order the chart draws them.
export const RUN_PHASES: readonly RunPhase[] = [
  'stopped',
  'simulate',
  'armed',
  'playing',
  'holding',
  'estop',
]

// GateHold is the gate a run waits at: a WAIT_OPERATOR segment, or an operator
// Hold with an empty segment id.
export interface GateHold {
  segmentId: string
  label: string
  atNs: number
}

// RunState is one state of a Timeline run. gate is set while the run waits:
// in holding, and in simulate while a rehearsal waits at a gate, which never
// moves actuators. released holds the WAIT_OPERATOR segment ids this run has
// passed, so a gate holds once per run.
export interface RunState {
  phase: RunPhase
  boundsLoaded: boolean
  safetyVerified: boolean
  actuatorsMoving: boolean
  estopLatched: boolean
  gate: GateHold | null
  released: readonly string[]
  estopReason: string
}

// RunEvent is one TimelineRun.tla action. HitGate and ReleaseGate also pause
// and resume a simulation at a gate, which the specification folds into its
// simulate phase.
export type RunEvent =
  | { type: 'StartSimulate' }
  | { type: 'StopSimulate' }
  | { type: 'ArmTimeline' }
  | { type: 'DisarmTimeline' }
  | { type: 'CallGo' }
  | { type: 'HitGate'; gate: GateHold }
  | { type: 'ReleaseGate' }
  | { type: 'FinishRun' }
  | { type: 'TriggerEstop'; reason: string }
  | { type: 'ClearEstop' }

// initialRun is TimelineRun.tla's Init.
export const initialRun: RunState = {
  phase: 'stopped',
  boundsLoaded: false,
  safetyVerified: false,
  actuatorsMoving: false,
  estopLatched: false,
  gate: null,
  released: [],
  estopReason: '',
}

// reduceRun applies one action to a run. An action whose TLA guard does not
// hold returns the same state object, so callers can detect a refused press.
export function reduceRun(run: RunState, event: RunEvent): RunState {
  switch (event.type) {
    case 'StartSimulate':
      if (run.phase !== 'stopped') return run
      return {
        ...run,
        phase: 'simulate',
        safetyVerified: true,
        actuatorsMoving: false,
        gate: null,
        released: [],
      }
    case 'StopSimulate':
      if (run.phase !== 'simulate') return run
      return { ...run, phase: 'stopped', actuatorsMoving: false, gate: null }
    case 'ArmTimeline':
      if (run.phase !== 'stopped' || run.estopLatched) return run
      return {
        ...run,
        phase: 'armed',
        boundsLoaded: true,
        safetyVerified: true,
        actuatorsMoving: false,
        gate: null,
        released: [],
      }
    case 'DisarmTimeline':
      if (run.phase !== 'armed') return run
      return { ...run, phase: 'stopped', actuatorsMoving: false }
    case 'CallGo':
      if (run.phase !== 'armed' || !canMove(run)) return run
      return { ...run, phase: 'playing', actuatorsMoving: true }
    case 'HitGate':
      return hitGate(run, event.gate)
    case 'ReleaseGate':
      return releaseGate(run)
    case 'FinishRun':
      if (run.phase !== 'playing' && run.phase !== 'holding') return run
      return { ...run, phase: 'stopped', actuatorsMoving: false, gate: null }
    case 'TriggerEstop':
      if (!isLive(run.phase)) return run
      return {
        ...run,
        phase: 'estop',
        actuatorsMoving: false,
        estopLatched: true,
        gate: null,
        estopReason: event.reason,
      }
    case 'ClearEstop':
      if (run.phase !== 'estop') return run
      return {
        ...run,
        phase: 'stopped',
        actuatorsMoving: false,
        estopLatched: false,
        estopReason: '',
        released: [],
      }
  }
}

// hitGate holds a playing run at a gate, or pauses a simulation there.
function hitGate(run: RunState, gate: GateHold): RunState {
  if (run.phase === 'playing') {
    return { ...run, phase: 'holding', actuatorsMoving: false, gate }
  }
  if (run.phase === 'simulate' && !run.gate) return { ...run, gate }
  return run
}

// releaseGate resumes a held run, or a simulation waiting at a gate, and
// records a WAIT_OPERATOR segment as released for the rest of the run.
function releaseGate(run: RunState): RunState {
  // Refuse a release unless a gate holds and, live, every safety guard holds.
  const gate = run.gate
  if (!gate) return run
  if (run.phase === 'holding' && !canMove(run)) return run
  if (run.phase !== 'holding' && run.phase !== 'simulate') return run

  // Pass the gate and resume the run's clock.
  const released = gate.segmentId
    ? [...run.released, gate.segmentId]
    : run.released
  if (run.phase === 'simulate') return { ...run, gate: null, released }
  return {
    ...run,
    phase: 'playing',
    actuatorsMoving: true,
    gate: null,
    released,
  }
}

// canMove is the shared guard of CallGo and ReleaseGate.
function canMove(run: RunState): boolean {
  return run.boundsLoaded && run.safetyVerified && !run.estopLatched
}

// isLive reports whether a phase has armed hardware TriggerEstop can halt.
export function isLive(phase: RunPhase): boolean {
  return phase === 'armed' || phase === 'playing' || phase === 'holding'
}

// isClockRunning reports whether the run's playhead advances: a live run
// playing, or a simulation not waiting at a gate.
export function isClockRunning(run: RunState): boolean {
  return run.phase === 'playing' || (run.phase === 'simulate' && !run.gate)
}

// checkRunInvariants returns the names of the TimelineRun.tla invariants run
// violates, or an empty list.
export function checkRunInvariants(run: RunState): string[] {
  const broken: string[] = []
  if (run.actuatorsMoving && !(run.phase === 'playing' && canMove(run))) {
    broken.push('NoMotionWithoutSafety')
  }
  if (run.estopLatched && (run.phase === 'armed' || run.phase === 'playing')) {
    broken.push('NoArmOrPlayWhenEstopLatched')
  }
  if (run.phase === 'simulate' && run.actuatorsMoving) {
    broken.push('SimulateNeverActuates')
  }
  if (run.phase === 'estop' && (run.actuatorsMoving || !run.estopLatched)) {
    broken.push('EstopHaltsAndLatches')
  }
  return broken
}

// TransportPress is a transport bar button.
export type TransportPress =
  | 'simulate'
  | 'arm'
  | 'disarm'
  | 'play'
  | 'hold'
  | 'go'
  | 'stop'
  | 'estop'
  | 'clear'

// transportPresses returns the buttons a run's state allows, in bar order.
// Each one dispatches an action whose guard holds, so no shown press is
// refused.
export function transportPresses(run: RunState): TransportPress[] {
  switch (run.phase) {
    case 'stopped':
      return ['simulate', 'arm']
    case 'simulate':
      return [run.gate ? 'go' : 'hold', 'stop']
    case 'armed':
      return ['play', 'disarm', 'estop']
    case 'playing':
      return ['hold', 'stop', 'estop']
    case 'holding':
      return ['go', 'stop', 'estop']
    case 'estop':
      return ['clear']
  }
}

// pressEvent is the action a transport press dispatches in a run's state, or
// null when the press does nothing there. hold is an operator gate at atNs.
export function pressEvent(
  run: RunState,
  press: TransportPress,
  atNs: number,
): RunEvent | null {
  switch (press) {
    case 'simulate':
      return { type: 'StartSimulate' }
    case 'arm':
      return { type: 'ArmTimeline' }
    case 'disarm':
      return { type: 'DisarmTimeline' }
    case 'play':
      return { type: 'CallGo' }
    case 'hold':
      return {
        type: 'HitGate',
        gate: { segmentId: '', label: 'Operator hold', atNs },
      }
    case 'go':
      return { type: 'ReleaseGate' }
    case 'stop':
      if (run.phase === 'simulate') return { type: 'StopSimulate' }
      return isLive(run.phase) ? { type: 'FinishRun' } : null
    case 'estop':
      return { type: 'TriggerEstop', reason: 'E-stop pressed' }
    case 'clear':
      return { type: 'ClearEstop' }
  }
}

// RunTone is the chart group of a phase, which picks its color.
export type RunTone = 'idle' | 'preview' | 'ready' | 'live' | 'wait' | 'fault'

// runTone returns the chart group TimelineRun.view.ts gives a run, with a
// simulation waiting at a gate shown as waiting.
export function runTone(run: RunState): RunTone {
  if (run.phase === 'simulate' && run.gate) return 'wait'
  return phaseTones[run.phase]
}

// phaseTones maps each phase to TimelineRun.view.ts's group.
const phaseTones: Record<RunPhase, RunTone> = {
  stopped: 'idle',
  simulate: 'preview',
  armed: 'ready',
  playing: 'live',
  holding: 'wait',
  estop: 'fault',
}

// runLabel returns the words the transport bar shows for a run's state.
export function runLabel(run: RunState): string {
  switch (run.phase) {
    case 'stopped':
      return 'Stopped'
    case 'simulate':
      return run.gate ? `Simulating: ${run.gate.label}` : 'Simulating'
    case 'armed':
      return 'Armed'
    case 'playing':
      return 'Playing live'
    case 'holding':
      return `Holding: ${run.gate?.label ?? 'gate'}`
    case 'estop':
      return 'E-stop latched'
  }
}

// OperatorCue is the live-show state an operator console announces for a run.
// Each names one or more TimelineRun.tla phases: STANDBY is stopped, SIMULATE
// is simulate, READY is armed, RUNNING is playing, HOLDING is holding, and
// ESTOP is estop.
export type OperatorCue =
  | 'STANDBY'
  | 'SIMULATE'
  | 'READY'
  | 'RUNNING'
  | 'HOLDING'
  | 'ESTOP'

// OperatorBanner is the console's state banner: the cue, the words it shows
// in capitals, and a detail line naming the gate or the E-stop reason.
export interface OperatorBanner {
  cue: OperatorCue
  title: string
  detail: string
}

// operatorBanner returns the banner an operator console shows for a run.
export function operatorBanner(run: RunState): OperatorBanner {
  switch (run.phase) {
    case 'stopped':
      return { cue: 'STANDBY', title: 'STANDBY', detail: 'Hardware disarmed' }
    case 'simulate':
      return {
        cue: 'SIMULATE',
        title: 'SIMULATE',
        detail: run.gate
          ? `Rehearsal waiting: ${run.gate.label}`
          : 'Rehearsal, hardware disarmed',
      }
    case 'armed':
      return { cue: 'READY', title: 'READY', detail: 'Safety bounds loaded' }
    case 'playing':
      return { cue: 'RUNNING', title: 'RUNNING', detail: 'Actuators live' }
    case 'holding':
      return {
        cue: 'HOLDING',
        title: 'HOLDING AT GATE',
        detail: run.gate?.label ?? 'Gate',
      }
    case 'estop':
      return {
        cue: 'ESTOP',
        title: 'E-STOP LATCHED',
        detail: run.estopReason || 'E-stop latched',
      }
  }
}

// operatorPrimary returns the one large press an operator console offers for
// a run: GO when READY, RELEASE GATE at a gate, HOLD while running, and Arm in
// STANDBY. It is always one of transportPresses(run), so its action's guard
// holds; an E-stop latched run has none, because clearing needs a confirmation.
export function operatorPrimary(run: RunState): TransportPress | null {
  const allowed = transportPresses(run)
  return PRIMARY_ORDER.find((press) => allowed.includes(press)) ?? null
}

// PRIMARY_ORDER ranks the presses operatorPrimary picks from.
const PRIMARY_ORDER: readonly TransportPress[] = ['go', 'play', 'hold', 'arm']
