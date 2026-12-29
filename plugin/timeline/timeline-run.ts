// Display projection of the standing TimelineRunService state. The service owns
// all state transitions, control lease ownership, lease expiry, and output
// confirmation; this module projects RunSnapshot into viewer labels, banners,
// allowed transport presses, and outbound SendCommandRequest payloads.
import {
  ControlLeaseStatus,
  GateHoldReason,
  OutputReportStatus,
  RunCommandKind,
  TimelineRunState,
  type ControlLease,
  type OutputStatus,
  type RunSnapshot,
  type SendCommandRequest,
} from '@s4wave/sdk/timeline/runner/runner.pb.js'

// RunPhase is TimelineRun.tla's phase.
export type RunPhase =
  | 'stopped'
  | 'simulate'
  | 'armed'
  | 'playing'
  | 'holding'
  | 'estop'

// LeaseStatus is the viewer projection of ControlLeaseStatus.
export type LeaseStatus = 'available' | 'held' | 'lost'

// OutputReportState is the viewer projection of OutputReportStatus.
export type OutputReportState = 'unknown' | 'confirmed' | 'stopped'

// ControlLeaseView is the display projection of a service-owned ControlLease.
export interface ControlLeaseView {
  status: LeaseStatus
  holderId: string
  holderName: string
  leaseId: string
  expiresAtUnixMs: number
  lastHolderId: string
  lastHolderName: string
}

// OutputStatusView is the display projection of one tracked output status.
export interface OutputStatusView {
  outputId: string
  name: string
  status: OutputReportState
  detail: string
  reportedAtUnixMs: number
}

// GateHold is the gate a run waits at: a WAIT_OPERATOR segment, or an operator
// Hold with an empty segment id.
export interface GateHold {
  segmentId: string
  label: string
  atNs: number
  reason?: GateHoldReason
  portName?: string
}

// RunState is the viewer's read-only display state projected from the standing
// TimelineRunService RunSnapshot.
export interface RunState {
  phase: RunPhase
  boundsLoaded: boolean
  safetyVerified: boolean
  actuatorsMoving: boolean
  estopLatched: boolean
  estopReason: string
  gate: GateHold | null
  released: readonly string[]
  timelineNs: number
  playheadRunning: boolean
  lease: ControlLeaseView
  outputsKnown: boolean
  outputs: readonly OutputStatusView[]
  armedOutputIds: readonly string[]
  readinessRequired: boolean
  replayMode: boolean
  loopEnabled: boolean
  loopStartNs: bigint
  loopEndNs: bigint
  loopCount: bigint
  revision: bigint
  updatedAtUnixMs: number
}

// initialLease is an unheld control lease before any snapshot arrives.
export const initialLease: ControlLeaseView = {
  status: 'available',
  holderId: '',
  holderName: '',
  leaseId: '',
  expiresAtUnixMs: 0,
  lastHolderId: '',
  lastHolderName: '',
}

// initialRun is the display state before the first service snapshot arrives.
export const initialRun: RunState = {
  phase: 'stopped',
  boundsLoaded: false,
  safetyVerified: false,
  actuatorsMoving: false,
  estopLatched: false,
  estopReason: '',
  gate: null,
  released: [],
  timelineNs: 0,
  playheadRunning: false,
  lease: initialLease,
  outputsKnown: true,
  outputs: [],
  armedOutputIds: [],
  readinessRequired: false,
  replayMode: false,
  loopEnabled: false,
  loopStartNs: 0n,
  loopEndNs: 0n,
  loopCount: 0n,
  revision: 0n,
  updatedAtUnixMs: 0,
}

// phaseFromProto maps a protobuf TimelineRunState to TimelineRun.tla's phase.
function phaseFromProto(state: TimelineRunState | undefined): RunPhase {
  switch (state) {
    case TimelineRunState.SIMULATING:
      return 'simulate'
    case TimelineRunState.ARMED:
      return 'armed'
    case TimelineRunState.RUNNING:
      return 'playing'
    case TimelineRunState.HOLDING:
      return 'holding'
    case TimelineRunState.ESTOP:
      return 'estop'
    default:
      return 'stopped'
  }
}

// leaseFromProto projects a protobuf ControlLease into ControlLeaseView.
function leaseFromProto(lease: ControlLease | undefined): ControlLeaseView {
  // Map the proto enum to the display lease status.
  let status: LeaseStatus = 'available'
  if (lease?.status === ControlLeaseStatus.HELD) {
    status = 'held'
  } else if (lease?.status === ControlLeaseStatus.LOST) {
    status = 'lost'
  }

  // Normalize missing optional fields to empty strings or zero.
  return {
    status,
    holderId: lease?.holderId ?? '',
    holderName: lease?.holderName ?? '',
    leaseId: lease?.leaseId ?? '',
    expiresAtUnixMs: Number(lease?.expiresAtUnixMs ?? 0n),
    lastHolderId: lease?.lastHolderId ?? '',
    lastHolderName: lease?.lastHolderName ?? '',
  }
}

// outputFromProto projects one protobuf OutputStatus into OutputStatusView.
function outputFromProto(output: OutputStatus): OutputStatusView {
  let status: OutputReportState = 'unknown'
  if (output.status === OutputReportStatus.CONFIRMED) {
    status = 'confirmed'
  } else if (output.status === OutputReportStatus.STOPPED) {
    status = 'stopped'
  }
  return {
    outputId: output.outputId ?? '',
    name: output.name || output.outputId || 'Output',
    status,
    detail: output.detail ?? '',
    reportedAtUnixMs: Number(output.reportedAtUnixMs ?? 0n),
  }
}

// runStateFromSnapshot projects an authoritative RunSnapshot from the standing
// TimelineRunService into a display-only RunState.
export function runStateFromSnapshot(snapshot: RunSnapshot): RunState {
  // Decode the phase and optional gate hold.
  const phase = phaseFromProto(snapshot.state)
  const gate: GateHold | null =
    snapshot.hasGateHold || phase === 'holding'
      ? {
          segmentId: snapshot.holdingSegmentId ?? '',
          label: snapshot.holdingGateLabel || 'Gate',
          atNs: Number(snapshot.holdingAtNs ?? snapshot.timelineNs ?? 0n),
          reason: snapshot.holdingReason,
          portName: snapshot.holdingPortName || undefined,
        }
      : null

  // Project lease, tracked outputs, and playhead timing.
  const lease = leaseFromProto(snapshot.lease)
  const outputs = (snapshot.outputs ?? []).map(outputFromProto)
  const readinessRequired = !!snapshot.readinessRequired
  const outputsKnown =
    snapshot.outputsKnown ??
    (!readinessRequired && outputs.every((o) => o.status !== 'unknown'))
  return {
    phase,
    boundsLoaded: !!snapshot.boundsLoaded,
    safetyVerified: !!snapshot.safetyVerified,
    actuatorsMoving: !!snapshot.actuatorsMoving,
    estopLatched: !!snapshot.estopLatched,
    estopReason: snapshot.estopReason ?? '',
    gate,
    released: [...(snapshot.releasedGateIds ?? [])],
    timelineNs: Number(snapshot.timelineNs ?? 0n),
    playheadRunning: !!snapshot.playheadRunning,
    lease,
    outputsKnown,
    outputs,
    armedOutputIds: [...(snapshot.armedOutputIds ?? [])],
    readinessRequired,
    replayMode: !!snapshot.replayMode,
    loopEnabled: !!snapshot.loopEnabled,
    loopStartNs: snapshot.loopStartNs ?? 0n,
    loopEndNs: snapshot.loopEndNs ?? 0n,
    loopCount: snapshot.loopCount ?? 0n,
    revision: snapshot.revision ?? 0n,
    updatedAtUnixMs: Number(snapshot.updatedAtUnixMs ?? 0n),
  }
}

// isLive reports whether a phase has hardware armed or under live control.
function isLive(phase: RunPhase): boolean {
  return phase === 'armed' || phase === 'playing' || phase === 'holding'
}

// isClockRunning reports whether the playhead advances in this run state.
export function isClockRunning(run: RunState): boolean {
  return (
    run.playheadRunning ||
    run.phase === 'playing' ||
    (run.phase === 'simulate' && !run.gate)
  )
}

// isControlHolder reports whether viewerId holds the active control lease.
export function isControlHolder(run: RunState, viewerId: string): boolean {
  return (
    viewerId !== '' &&
    run.lease.status === 'held' &&
    run.lease.holderId === viewerId
  )
}

// canScrubPlayhead reports whether scrubbing is permitted in run's current
// phase, matching TimelineRun.tla PreviewActivity and Go TimelineRun.Seek.
export function canScrubPlayhead(run: RunState): boolean {
  return (
    !run.estopLatched && (run.phase === 'stopped' || run.phase === 'simulate')
  )
}

// canEditKeyframes reports whether keyframe editing is permitted in run's
// current phase without mutating a live pinned revision.
export function canEditKeyframes(run: RunState): boolean {
  return (
    !run.estopLatched && (run.phase === 'stopped' || run.phase === 'simulate')
  )
}

// editBlockedReason explains why keyframe editing is blocked in a live or
// faulted run phase, or returns null while preview editing is allowed.
export function editBlockedReason(run: RunState): string | null {
  if (canEditKeyframes(run)) return null
  if (run.estopLatched || run.phase === 'estop') {
    return 'Clear E-stop before editing keyframes'
  }
  return 'Stop or disarm the run before editing keyframes'
}

// canArmOutputs reports whether viewerId satisfies every TimelineRun.tla
// ArmTimeline precondition for arming named outputs from STOPPED.
export function canArmOutputs(
  run: RunState,
  viewerId: string,
  connected: boolean,
): boolean {
  return (
    connected &&
    isControlHolder(run, viewerId) &&
    run.phase === 'stopped' &&
    !run.estopLatched &&
    run.outputsKnown &&
    !run.readinessRequired &&
    run.outputs.every((o) => o.status !== 'unknown')
  )
}

// checkRunInvariants returns the names of any TimelineRun.tla invariants run
// breaks, or an empty list when all invariants hold.
export function checkRunInvariants(run: RunState): string[] {
  // Check the original actuation and E-stop invariants.
  const broken: string[] = []
  if (
    run.actuatorsMoving &&
    !(
      run.phase === 'playing' &&
      run.boundsLoaded &&
      run.safetyVerified &&
      !run.estopLatched
    )
  ) {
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

  // Check lease ownership, unknown outputs, readiness, and named-output invariants.
  if (
    (run.phase === 'simulate' ||
      run.phase === 'armed' ||
      run.phase === 'playing') &&
    (run.lease.status !== 'held' || run.lease.holderId === '')
  ) {
    broken.push('NoRunWithoutLease')
  }
  if (
    run.lease.status === 'lost' &&
    (run.lease.holderId !== '' ||
      run.actuatorsMoving ||
      (run.phase !== 'stopped' && run.phase !== 'estop'))
  ) {
    broken.push('LostLeaseStopsCommands')
  }
  if (!run.outputsKnown && (isLive(run.phase) || run.actuatorsMoving)) {
    broken.push('UnknownOutputsUntilReported')
  }
  if (
    run.readinessRequired &&
    (isLive(run.phase) || run.actuatorsMoving || run.outputsKnown)
  ) {
    broken.push('ReadinessBeforeRearm')
  }
  if (
    (run.phase === 'stopped' || run.phase === 'simulate') &&
    run.armedOutputIds.length > 0
  ) {
    broken.push('OnlyArmedNamedOutputsActuate')
  }
  return broken
}

// TransportPress is one button press the transport bar or console can request.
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

// transportPresses returns the presses shown for a run's current phase.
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

// pressCommand builds the SendCommandRequest for a transport press, or null
// when the press does not apply in run's phase.
export function pressCommand(
  run: RunState,
  press: TransportPress,
  atNs: number,
  holderId: string,
  leaseId: string,
): SendCommandRequest | null {
  const base = { holderId, leaseId }
  switch (press) {
    case 'simulate':
      return { ...base, command: RunCommandKind.SIMULATE }
    case 'arm':
      return { ...base, command: RunCommandKind.ARM }
    case 'disarm':
      return { ...base, command: RunCommandKind.DISARM }
    case 'play':
      return { ...base, command: RunCommandKind.PLAY }
    case 'hold':
      return {
        ...base,
        command: RunCommandKind.HOLD,
        gateLabel: 'Operator hold',
        timelineNs: BigInt(Math.max(0, Math.round(atNs))),
      }
    case 'go':
      return {
        ...base,
        command: RunCommandKind.GO,
        gateSegmentId: run.gate?.segmentId ?? '',
      }
    case 'stop':
      return run.phase === 'simulate' || isLive(run.phase)
        ? { ...base, command: RunCommandKind.STOP }
        : null
    case 'estop':
      return {
        holderId,
        leaseId: '',
        command: RunCommandKind.ESTOP,
        reason: 'E-stop pressed',
      }
    case 'clear':
      return { ...base, command: RunCommandKind.CLEAR_ESTOP }
  }
}

// leaseSummary formats a concise status string naming the control lease state
// and current holder for the viewer.
export function leaseSummary(run: RunState, viewerId: string): string {
  if (run.lease.status === 'held') {
    if (viewerId !== '' && run.lease.holderId === viewerId) {
      return 'You hold control'
    }
    const holder = run.lease.holderName || run.lease.holderId
    return `Control held by ${holder}`
  }
  if (run.lease.status === 'lost') {
    const previous = run.lease.lastHolderName || run.lease.lastHolderId
    return previous ? `Control lease lost (${previous})` : 'Control lease lost'
  }
  return 'No controller'
}

// canCheckReadiness reports whether viewerId can trigger a readiness check to
// clear unknown or readiness-required outputs in the current phase.
export function canCheckReadiness(
  run: RunState,
  viewerId: string,
  connected: boolean,
): boolean {
  return (
    connected &&
    isControlHolder(run, viewerId) &&
    (run.readinessRequired || !run.outputsKnown) &&
    (run.phase === 'stopped' || run.phase === 'estop')
  )
}

// outputsSummary returns a concise warning naming unknown and stopped outputs
// after a lost lease, silent stop, or live-run restart, or null when ready.
export function outputsSummary(run: RunState): string | null {
  if (run.outputsKnown && !run.readinessRequired) return null
  const unknown = run.outputs
    .filter((o) => o.status === 'unknown')
    .map((o) => o.name)
  const stopped = run.outputs
    .filter((o) => o.status === 'stopped')
    .map((o) => o.name)
  if (unknown.length > 0 && stopped.length > 0) {
    return `Outputs unknown: ${unknown.join(', ')} (stopped: ${stopped.join(', ')})`
  }
  if (unknown.length > 0) {
    return `Outputs unknown: ${unknown.join(', ')}`
  }
  if (run.readinessRequired) {
    return 'Readiness check required before rearming'
  }
  return 'Outputs unknown until they report'
}

// controlBlockedReasons returns the disabled reason for each shown press when
// the service is disconnected, another operator holds control, the lease was
// lost, or outputs are unknown. E-stop remains available while connected.
export function controlBlockedReasons(
  run: RunState,
  viewerId: string,
  connected: boolean,
): Partial<Record<TransportPress, string>> {
  // Block every press when no standing TimelineRunService is connected.
  const out: Partial<Record<TransportPress, string>> = {}
  const presses = transportPresses(run)
  if (!connected) {
    for (const press of presses) {
      out[press] = 'No timeline-runner service is attached to this Timeline'
    }
    return out
  }

  // Block non-E-stop commands unless this viewer holds the active lease.
  const leaseReason = !isControlHolder(run, viewerId)
    ? run.lease.status === 'held'
      ? `Control is held by ${run.lease.holderName || run.lease.holderId}`
      : run.lease.status === 'lost'
        ? 'Control lease lost; request control and wait for outputs to report'
        : 'Request control to command this run'
    : undefined
  for (const press of presses) {
    if (press === 'estop') continue
    if (leaseReason) {
      out[press] = leaseReason
    }
  }

  // Block live commands while outputs remain unknown or readiness is required.
  if (!run.outputsKnown || run.readinessRequired) {
    const unknownReason =
      outputsSummary(run) ?? 'Outputs unknown until they report'
    for (const press of ['arm', 'play', 'clear'] as const) {
      if (presses.includes(press) && !out[press]) {
        out[press] = unknownReason
      }
    }
    if (run.phase === 'holding' && presses.includes('go') && !out.go) {
      out.go = unknownReason
    }
  }
  return out
}

// RunTone is the chart group of a phase, which picks its color.
export type RunTone = 'idle' | 'preview' | 'ready' | 'live' | 'wait' | 'fault'

// runTone returns the chart group TimelineRun.view.ts gives a run, with a
// simulation waiting at a gate shown as waiting and unknown outputs as fault.
export function runTone(run: RunState): RunTone {
  if ((!run.outputsKnown || run.readinessRequired) && run.phase === 'stopped') {
    return 'fault'
  }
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

// formatGateHoldReason returns explicit wording explaining why a gate holds.
export function formatGateHoldReason(hold: GateHold): string {
  const port = hold.portName || 'condition'
  switch (hold.reason) {
    case GateHoldReason.CONDITION_FALSE:
      return `Condition false on ${port}`
    case GateHoldReason.SIGNAL_STALE:
      return `Signal stale on ${port}`
    case GateHoldReason.SOURCE_LOST:
      return `Source lost on ${port}`
    default:
      return hold.label || 'Waiting for operator'
  }
}

// runLabel returns the words the transport bar shows for a run's state.
export function runLabel(run: RunState): string {
  switch (run.phase) {
    case 'stopped':
      return !run.outputsKnown || run.readinessRequired
        ? 'Stopped: outputs unknown'
        : 'Stopped'
    case 'simulate':
      if (run.replayMode) return 'Replaying'
      return run.gate
        ? `Simulating: ${formatGateHoldReason(run.gate)}`
        : 'Simulating'
    case 'armed':
      return 'Armed'
    case 'playing':
      return 'Playing live'
    case 'holding':
      return `Holding: ${run.gate ? formatGateHoldReason(run.gate) : 'gate'}`
    case 'estop':
      return 'E-stop latched'
  }
}

// OperatorCue is the live-show state an operator console announces for a run.
type OperatorCue =
  | 'STANDBY'
  | 'SIMULATE'
  | 'READY'
  | 'RUNNING'
  | 'HOLDING'
  | 'ESTOP'

// OperatorBanner is the console's state banner: the cue, the words it shows
// in capitals, and a detail line naming the gate, outputs status, or E-stop.
export interface OperatorBanner {
  cue: OperatorCue
  title: string
  detail: string
}

// operatorBanner returns the banner an operator console shows for a run.
export function operatorBanner(run: RunState): OperatorBanner {
  switch (run.phase) {
    case 'stopped':
      return {
        cue: 'STANDBY',
        title: 'STANDBY',
        detail:
          !run.outputsKnown || run.readinessRequired
            ? (outputsSummary(run) ?? 'Outputs unknown until they report')
            : 'Hardware disarmed',
      }
    case 'simulate':
      if (run.replayMode) {
        return {
          cue: 'SIMULATE',
          title: 'REPLAY',
          detail: 'Recording replay, hardware disarmed',
        }
      }
      return {
        cue: 'SIMULATE',
        title: 'SIMULATE',
        detail: run.gate
          ? `Rehearsal waiting: ${formatGateHoldReason(run.gate)}`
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
        detail: run.gate ? formatGateHoldReason(run.gate) : 'Gate',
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
// STANDBY. An E-stop latched run has none, because clearing needs confirmation.
export function operatorPrimary(run: RunState): TransportPress | null {
  const allowed = transportPresses(run)
  return PRIMARY_ORDER.find((press) => allowed.includes(press)) ?? null
}

// PRIMARY_ORDER ranks the presses operatorPrimary picks from.
const PRIMARY_ORDER: readonly TransportPress[] = ['go', 'play', 'hold', 'arm']
