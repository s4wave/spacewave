type State = {
  phase: string
  outputsKnown: boolean
  readinessRequired: boolean
}

export const title =
  'Timeline lifecycle: lease control, simulate, arm named outputs, stop/rearm readiness, restart recovery, and E-stop'

const labels: Record<string, string> = {
  stopped: 'Stopped (editing allowed)',
  simulate: 'Simulating or replaying (hardware disarmed)',
  armed: 'Armed (safety bounds locked on named outputs)',
  playing: 'Playing live (clock locked, armed outputs active)',
  holding: 'Holding at operator or sensor gate',
  estop: 'E-stop latched (local safe-land / halt)',
}

const groups: Record<string, string> = {
  stopped: 'idle',
  simulate: 'preview',
  armed: 'ready',
  playing: 'live',
  holding: 'wait',
  estop: 'fault',
}

export const state = (v: State) =>
  !v.outputsKnown && v.phase === 'stopped'
    ? v.readinessRequired
      ? 'Stopped (output unknown, readiness check required)'
      : 'Stopped (lease lost, outputs unknown)'
    : labels[v.phase]
export const group = (v: State) =>
  !v.outputsKnown && v.phase === 'stopped' ? 'fault' : groups[v.phase]
export const colors: Record<string, string> = {
  idle: 'tan',
  preview: 'purple',
  ready: 'yellow',
  live: 'teal',
  wait: 'orange',
  fault: 'pink',
}

export const step = (action: string, _from: State, _to: State) =>
  ({
    StartSimulate: 'press Simulate',
    StopSimulate: 'stop simulation',
    ArmTimeline: 'load safety bounds and Arm named outputs',
    DisarmTimeline: 'Disarm',
    CallGo: 'operator calls GO',
    HitGate: 'reach operator or sensor gate',
    ReleaseGate: 'operator confirms GO or condition met',
    FinishRun: 'run finishes and disarms',
    StopWithSilentOutput: 'stop with silent output (one stopped, one unknown)',
    CheckReadiness: 'check readiness (all outputs ready)',
    TriggerEstop: 'E-stop pressed or watchdog expires',
    ClearEstop: 'all actuators safe; operator clears E-stop',
    LoseLease: 'control lease lost (commands stop, outputs unknown)',
    OutputsReport: 'outputs report safe',
    RestartDuringHold: 'daemon restart preserves hold',
    RestartDuringRun: 'daemon restart disarms live run',
  })[action] ?? null
