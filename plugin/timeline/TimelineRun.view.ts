type State = { phase: string; outputsKnown: boolean }

export const title =
  'Timeline lifecycle: lease control, simulate, arm, live execution, gates, and E-stop recovery'

const labels: Record<string, string> = {
  stopped: 'Stopped (editing allowed)',
  simulate: 'Simulating in 3D Scene (hardware disarmed)',
  armed: 'Armed (safety bounds locked on Devices)',
  playing: 'Playing live (clock locked, actuators active)',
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
    ? 'Stopped (lease lost, outputs unknown)'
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
    ArmTimeline: 'load safety bounds and Arm',
    DisarmTimeline: 'Disarm',
    CallGo: 'operator calls GO',
    HitGate: 'reach operator or sensor gate',
    ReleaseGate: 'operator confirms GO or condition met',
    FinishRun: 'run finishes and disarms',
    TriggerEstop: 'E-stop pressed or watchdog expires',
    ClearEstop: 'all actuators safe; operator clears E-stop',
    LoseLease: 'control lease lost (commands stop, outputs unknown)',
    OutputsReport: 'outputs report safe',
  })[action] ?? null
