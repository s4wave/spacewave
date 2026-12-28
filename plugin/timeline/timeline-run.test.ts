import { describe, expect, it } from 'vitest'

import {
  ControlLeaseStatus,
  OutputReportStatus,
  RunCommandKind,
  TimelineRunState,
  type RunSnapshot,
} from '@s4wave/sdk/timeline/runner/runner.pb.js'

import {
  checkRunInvariants,
  controlBlockedReasons,
  initialRun,
  isClockRunning,
  isControlHolder,
  leaseSummary,
  operatorBanner,
  operatorPrimary,
  outputsSummary,
  pressCommand,
  runLabel,
  runStateFromSnapshot,
  runTone,
  transportPresses,
} from './timeline-run.js'

// snap constructs a valid RunSnapshot with optional overrides for display tests.
function snap(overrides: Partial<RunSnapshot> = {}): RunSnapshot {
  return {
    revision: 1n,
    state: TimelineRunState.STOPPED,
    boundsLoaded: false,
    safetyVerified: false,
    actuatorsMoving: false,
    estopLatched: false,
    estopReason: '',
    timelineNs: 0n,
    playheadRunning: false,
    holdingSegmentId: '',
    holdingGateLabel: '',
    holdingAtNs: 0n,
    hasGateHold: false,
    releasedGateIds: [],
    lease: {
      status: ControlLeaseStatus.HELD,
      holderId: 'op/ana',
      holderName: 'Ana',
      leaseId: 'lease-1',
      expiresAtUnixMs: 1_700_000_015_000n,
    },
    outputsKnown: true,
    outputs: [
      {
        outputId: 'track/drone-a',
        name: 'Drone A',
        status: OutputReportStatus.CONFIRMED,
      },
    ],
    updatedAtUnixMs: 1_700_000_000_000n,
    ...overrides,
  }
}

describe('runStateFromSnapshot and invariants', () => {
  it('starts in stopped initialRun satisfying all TimelineRun.tla invariants', () => {
    expect(initialRun.phase).toBe('stopped')
    expect(initialRun.lease.status).toBe('available')
    expect(initialRun.outputsKnown).toBe(true)
    expect(checkRunInvariants(initialRun)).toEqual([])
  })

  it('projects service snapshots across all phases cleanly', () => {
    const playing = runStateFromSnapshot(
      snap({
        state: TimelineRunState.RUNNING,
        boundsLoaded: true,
        safetyVerified: true,
        actuatorsMoving: true,
        playheadRunning: true,
        timelineNs: 2_500_000_000n,
      }),
    )
    expect(playing.phase).toBe('playing')
    expect(playing.actuatorsMoving).toBe(true)
    expect(playing.timelineNs).toBe(2_500_000_000)
    expect(isClockRunning(playing)).toBe(true)
    expect(isControlHolder(playing, 'op/ana')).toBe(true)
    expect(isControlHolder(playing, 'op/ben')).toBe(false)
    expect(checkRunInvariants(playing)).toEqual([])
  })

  it('flags broken safety, lease, and unknown-output invariants', () => {
    const noLeasePlaying = runStateFromSnapshot(
      snap({
        state: TimelineRunState.RUNNING,
        boundsLoaded: true,
        safetyVerified: true,
        actuatorsMoving: true,
        lease: { status: ControlLeaseStatus.AVAILABLE },
      }),
    )
    expect(checkRunInvariants(noLeasePlaying)).toContain('NoRunWithoutLease')

    const unknownOutputsArmed = runStateFromSnapshot(
      snap({
        state: TimelineRunState.ARMED,
        boundsLoaded: true,
        safetyVerified: true,
        outputsKnown: false,
      }),
    )
    expect(checkRunInvariants(unknownOutputsArmed)).toContain(
      'UnknownOutputsUntilReported',
    )

    const lostLeaseMoving = runStateFromSnapshot(
      snap({
        state: TimelineRunState.RUNNING,
        boundsLoaded: true,
        safetyVerified: true,
        actuatorsMoving: true,
        lease: { status: ControlLeaseStatus.LOST, lastHolderName: 'Ana' },
      }),
    )
    expect(checkRunInvariants(lostLeaseMoving)).toContain(
      'LostLeaseStopsCommands',
    )
  })
})

describe('control lease display and press mapping', () => {
  it('shows the holder to a second viewer and blocks non-E-stop presses', () => {
    const armed = runStateFromSnapshot(
      snap({
        state: TimelineRunState.ARMED,
        boundsLoaded: true,
        safetyVerified: true,
      }),
    )
    expect(leaseSummary(armed, 'op/ana')).toBe('You hold control')
    expect(leaseSummary(armed, 'op/ben')).toBe('Control held by Ana')

    const benBlocks = controlBlockedReasons(armed, 'op/ben', true)
    expect(benBlocks.play).toBe('Control is held by Ana')
    expect(benBlocks.disarm).toBe('Control is held by Ana')
    expect(benBlocks.estop).toBeUndefined()

    const anaBlocks = controlBlockedReasons(armed, 'op/ana', true)
    expect(anaBlocks).toEqual({})
  })

  it('shows lost lease and unknown outputs until outputs report', () => {
    const lost = runStateFromSnapshot(
      snap({
        state: TimelineRunState.STOPPED,
        lease: {
          status: ControlLeaseStatus.LOST,
          lastHolderId: 'op/ana',
          lastHolderName: 'Ana',
        },
        outputsKnown: false,
        outputs: [
          {
            outputId: 'track/drone-a',
            name: 'Drone A',
            status: OutputReportStatus.UNKNOWN,
          },
          {
            outputId: 'track/lights',
            name: 'Lights',
            status: OutputReportStatus.UNKNOWN,
          },
        ],
      }),
    )
    expect(checkRunInvariants(lost)).toEqual([])
    expect(leaseSummary(lost, 'op/ben')).toBe('Control lease lost (Ana)')
    expect(outputsSummary(lost)).toBe('Outputs unknown: Drone A, Lights')
    expect(runLabel(lost)).toBe('Stopped: outputs unknown')
    expect(runTone(lost)).toBe('fault')
    expect(operatorBanner(lost)).toEqual({
      cue: 'STANDBY',
      title: 'STANDBY',
      detail: 'Outputs unknown: Drone A, Lights',
    })

    // Even after Ben acquires a fresh lease, arm remains blocked until outputs report.
    const reacquired = runStateFromSnapshot(
      snap({
        state: TimelineRunState.STOPPED,
        lease: {
          status: ControlLeaseStatus.HELD,
          holderId: 'op/ben',
          holderName: 'Ben',
          leaseId: 'lease-2',
        },
        outputsKnown: false,
        outputs: [
          {
            outputId: 'track/drone-a',
            name: 'Drone A',
            status: OutputReportStatus.UNKNOWN,
          },
        ],
      }),
    )
    const benBlocks = controlBlockedReasons(reacquired, 'op/ben', true)
    expect(benBlocks.arm).toBe('Outputs unknown: Drone A')
  })

  it('maps every shown press into a protobuf SendCommandRequest', () => {
    const armed = runStateFromSnapshot(
      snap({
        state: TimelineRunState.ARMED,
        boundsLoaded: true,
        safetyVerified: true,
      }),
    )
    expect(transportPresses(armed)).toEqual(['play', 'disarm', 'estop'])
    expect(operatorPrimary(armed)).toBe('play')
    expect(pressCommand(armed, 'play', 0, 'op/ana', 'lease-1')).toEqual({
      holderId: 'op/ana',
      leaseId: 'lease-1',
      command: RunCommandKind.PLAY,
    })
    expect(pressCommand(armed, 'estop', 0, 'op/ben', '')).toEqual({
      holderId: 'op/ben',
      leaseId: '',
      command: RunCommandKind.ESTOP,
      reason: 'E-stop pressed',
    })
  })
})

describe('stop/rearm readiness, replay, and restart-hold projections', () => {
  it('shows stopped and unknown outputs together and blocks arm until readiness is checked', () => {
    const partialStop = runStateFromSnapshot(
      snap({
        state: TimelineRunState.STOPPED,
        outputsKnown: false,
        readinessRequired: true,
        outputs: [
          {
            outputId: 'track/drone-a',
            name: 'Drone A',
            status: OutputReportStatus.STOPPED,
          },
          {
            outputId: 'track/lights',
            name: 'Lights',
            status: OutputReportStatus.UNKNOWN,
          },
        ],
      }),
    )
    expect(checkRunInvariants(partialStop)).toEqual([])
    expect(outputsSummary(partialStop)).toBe(
      'Outputs unknown: Lights (stopped: Drone A)',
    )
    expect(runLabel(partialStop)).toBe('Stopped: outputs unknown')
    expect(controlBlockedReasons(partialStop, 'op/ana', true).arm).toBe(
      'Outputs unknown: Lights (stopped: Drone A)',
    )
  })

  it('permits a recovered hold without an active lease while zero motion occurs', () => {
    const recoveredHold = runStateFromSnapshot(
      snap({
        state: TimelineRunState.HOLDING,
        boundsLoaded: true,
        safetyVerified: true,
        actuatorsMoving: false,
        holdingSegmentId: 'seg/dancers',
        holdingGateLabel: 'Cue dancers',
        hasGateHold: true,
        lease: { status: ControlLeaseStatus.AVAILABLE },
      }),
    )
    expect(checkRunInvariants(recoveredHold)).toEqual([])
    expect(runLabel(recoveredHold)).toBe('Holding: Cue dancers')
  })

  it('projects non-live replay mode as disarmed preview', () => {
    const replaying = runStateFromSnapshot(
      snap({
        state: TimelineRunState.SIMULATING,
        safetyVerified: true,
        actuatorsMoving: false,
        replayMode: true,
      }),
    )
    expect(checkRunInvariants(replaying)).toEqual([])
    expect(runLabel(replaying)).toBe('Replaying')
    expect(operatorBanner(replaying)).toEqual({
      cue: 'SIMULATE',
      title: 'REPLAY',
      detail: 'Recording replay, hardware disarmed',
    })
  })
})
