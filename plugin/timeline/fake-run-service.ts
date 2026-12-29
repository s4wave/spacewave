import {
  ControlLeaseStatus,
  GateHoldReason,
  OutputReportStatus,
  RunCommandKind,
  TimelineRunState,
  type AcquireControlRequest,
  type AcquireControlResponse,
  type CheckReadinessRequest,
  type CheckReadinessResponse,
  type ControlLease,
  type GetRunStateRequest,
  type GetRunStateResponse,
  type OutputStatus,
  type ReleaseControlRequest,
  type ReleaseControlResponse,
  type ReportOutputRequest,
  type ReportOutputResponse,
  type RunSnapshot,
  type SendCommandRequest,
  type SendCommandResponse,
  type WatchRunStateRequest,
  type WatchRunStateResponse,
} from '@s4wave/sdk/timeline/runner/runner.pb.js'
import type { Timeline } from '@s4wave/sdk/timeline/timeline.pb.js'

import {
  buildTimelineModel,
  nextStop,
  type TimelineModel,
} from './timeline-model.js'
import type { TimelineRunClient } from './timeline-transport.js'

// FakeOutputCommandKind labels one live output directive observed by a FakeOutputSink.
export type FakeOutputCommandKind = 'arm' | 'play' | 'hold' | 'stop' | 'estop'

// FakeOutputSink models one controllable fake output attached to FakeTimelineRunService.
export interface FakeOutputSink {
  onLiveCommand?(kind: 'arm' | 'play' | 'hold', timelineNs: number): void
  onStop?(kind: 'stop' | 'estop'): { confirmed: boolean; detail?: string }
  onCheckReadiness?(): { confirmed: boolean; detail?: string }
}

// FakeTimelineRunService is a deterministic in-memory stand-in for the Go
// RunService used in Vitest tests. It mirrors the service-owned state chart,
// single control lease with holder and expiry, second-holder refusal, named
// output isolation, silent-stop readiness checks, and daemon restart recovery.
export class FakeTimelineRunService implements TimelineRunClient {
  private model: TimelineModel
  private hasSafetyBounds: boolean
  private activeTrackIds: string[]
  private readonly defaultTtlMs: number
  private readonly outputSinks = new Map<string, FakeOutputSink>()
  private nowMs: number
  private revision = 1n
  private leaseSeq = 0
  private state: TimelineRunState = TimelineRunState.STOPPED
  private boundsLoaded = false
  private safetyVerified = false
  private estopLatched = false
  private estopReason = ''
  private timelineNs = 0
  private playheadStartedMs = 0
  private playheadRunning = false
  private replayMode = false
  private loopEnabled = false
  private loopStartNs = 0
  private loopEndNs = 0
  private loopCount = 0n
  private holdingSegmentId = ''
  private holdingGateLabel = ''
  private holdingAtNs = 0
  private holdingReason: GateHoldReason = GateHoldReason.UNKNOWN
  private holdingPortName = ''
  private hasGateHold = false
  private readonly released = new Set<string>()
  private lease: ControlLease = { status: ControlLeaseStatus.AVAILABLE }
  private readonly outputs = new Map<string, OutputStatus>()
  private armedOutputIds: string[] = []
  private outputsLostPending = false
  private readinessRequired = false
  private readonly watchers = new Set<(snap: RunSnapshot) => void>()

  constructor(
    timeline: Timeline,
    options: {
      nowMs?: number
      defaultTtlMs?: number
      outputSinks?: Record<string, FakeOutputSink>
    } = {},
  ) {
    this.model = buildTimelineModel(timeline)
    this.hasSafetyBounds = !!timeline.safetyBounds
    this.activeTrackIds = (timeline.tracks ?? [])
      .filter((t) => !!t.id && !t.muted)
      .map((t) => t.id!)
      .sort()
    this.nowMs = options.nowMs ?? 1_700_000_000_000
    this.defaultTtlMs = options.defaultTtlMs ?? 15_000
    for (const [id, sink] of Object.entries(options.outputSinks ?? {})) {
      this.outputSinks.set(id, sink)
    }
    for (const track of timeline.tracks ?? []) {
      if (!track.id) continue
      this.outputs.set(track.id, {
        outputId: track.id,
        name: track.name || track.id,
        status: OutputReportStatus.CONFIRMED,
        detail: 'Ready',
      })
    }
    if (this.outputs.size === 0) {
      this.outputs.set('run/outputs', {
        outputId: 'run/outputs',
        name: 'Run outputs',
        status: OutputReportStatus.CONFIRMED,
        detail: 'Ready',
      })
    }
  }

  // updateTimeline edits the Timeline while stopped or simulating without
  // sending any command to registered outputs.
  updateTimeline(timeline: Timeline) {
    if (
      this.state !== TimelineRunState.STOPPED &&
      this.state !== TimelineRunState.SIMULATING
    ) {
      return
    }
    this.model = buildTimelineModel(timeline)
    this.hasSafetyBounds = !!timeline.safetyBounds
    this.activeTrackIds = (timeline.tracks ?? [])
      .filter((t) => !!t.id && !t.muted)
      .map((t) => t.id!)
      .sort()
    this.revision++
    this.broadcast()
  }

  // restart simulates a daemon restart: a HOLDING gate remains HOLDING with its
  // HoldingSegmentId intact, while a live ARMED or RUNNING run returns disarmed
  // (STOPPED) with outputs unknown until readiness is checked again.
  restart() {
    this.checkDeadlines()
    this.lease = { status: ControlLeaseStatus.AVAILABLE }
    this.playheadRunning = false
    this.replayMode = false
    this.loopEnabled = false
    this.loopStartNs = 0
    this.loopEndNs = 0
    this.loopCount = 0n

    if (this.state === TimelineRunState.HOLDING) {
      this.revision++
      this.broadcast()
      return
    }

    if (
      this.state === TimelineRunState.ARMED ||
      this.state === TimelineRunState.RUNNING
    ) {
      const targets =
        this.armedOutputIds.length > 0
          ? [...this.armedOutputIds]
          : [...this.outputs.keys()]
      this.resetPlayhead()
      this.state = TimelineRunState.STOPPED
      this.boundsLoaded = false
      this.armedOutputIds = []
      this.readinessRequired = true
      this.outputsLostPending = true
      for (const id of targets) {
        const entry = this.outputs.get(id)
        if (entry) {
          entry.status = OutputReportStatus.UNKNOWN
          entry.detail =
            'Daemon restarted during live run; readiness check required'
          entry.reportedAtUnixMs = 0n
        }
      }
      this.revision++
      this.broadcast()
      return
    }

    if (this.state === TimelineRunState.SIMULATING) {
      this.resetPlayhead()
      this.state = TimelineRunState.STOPPED
    }
    this.revision++
    this.broadcast()
  }

  // advanceTime moves the synthetic service clock forward by ms, enforcing
  // lease expiry, preview loops, and playhead gate or timeline-end transitions.
  advanceTime(ms: number) {
    this.nowMs += ms
    if (this.checkDeadlines()) {
      this.broadcast()
    }
  }

  // setConditionHold places the fake run in HOLDING with a condition reason.
  setConditionHold(
    segmentId: string,
    portName: string,
    reason: GateHoldReason,
    label: string,
    atNs: number,
  ) {
    this.state = TimelineRunState.HOLDING
    this.playheadRunning = false
    this.timelineNs = atNs
    this.hasGateHold = true
    this.holdingSegmentId = segmentId
    this.holdingGateLabel = label
    this.holdingAtNs = atNs
    this.holdingReason = reason
    this.holdingPortName = portName
    this.revision++
    this.broadcast()
  }

  // snapshot returns the current authoritative RunSnapshot.
  snapshot(): RunSnapshot {
    this.checkDeadlines()
    return this.buildSnapshot()
  }

  async GetRunState(
    _request: GetRunStateRequest,
  ): Promise<GetRunStateResponse> {
    if (this.checkDeadlines()) this.broadcast()
    return { snapshot: this.buildSnapshot() }
  }

  async *WatchRunState(
    _request: WatchRunStateRequest,
    abortSignal?: AbortSignal,
  ): AsyncIterable<WatchRunStateResponse> {
    // Queue pushed snapshots so each watcher receives the initial state and
    // every update in order until aborted.
    const queue: RunSnapshot[] = [this.snapshot()]
    let wake: (() => void) | null = null
    const push = (snap: RunSnapshot) => {
      queue.push(snap)
      wake?.()
      wake = null
    }
    this.watchers.add(push)
    const onAbort = () => {
      wake?.()
      wake = null
    }
    abortSignal?.addEventListener('abort', onAbort, { once: true })

    try {
      while (!abortSignal?.aborted) {
        const next = queue.shift()
        if (next) {
          yield { snapshot: next }
          continue
        }
        await new Promise<void>((resolve) => {
          wake = resolve
        })
      }
    } finally {
      this.watchers.delete(push)
      abortSignal?.removeEventListener('abort', onAbort)
    }
  }

  async AcquireControl(
    request: AcquireControlRequest,
  ): Promise<AcquireControlResponse> {
    // Enforce expiry before checking whether another holder owns control.
    const holderId = request.holderId ?? ''
    if (!holderId) {
      throw new Error('holder_id is required')
    }
    const holderName = request.holderName || holderId
    const ttlMs =
      request.ttlMs && request.ttlMs > 0n
        ? Number(request.ttlMs)
        : this.defaultTtlMs
    const expired = this.checkDeadlines()
    if (
      this.lease.status === ControlLeaseStatus.HELD &&
      this.lease.holderId !== holderId
    ) {
      if (expired) this.broadcast()
      const holder = this.lease.holderName || this.lease.holderId || 'operator'
      return {
        granted: false,
        refusedReason: `control is held by ${holder}`,
        snapshot: this.buildSnapshot(),
      }
    }

    // Grant a new lease or renew the active holder's lease.
    if (this.lease.status !== ControlLeaseStatus.HELD) {
      this.leaseSeq++
      this.lease.leaseId = `lease-${this.leaseSeq}`
    }
    this.lease = {
      status: ControlLeaseStatus.HELD,
      holderId,
      holderName,
      leaseId: this.lease.leaseId,
      expiresAtUnixMs: BigInt(this.nowMs + ttlMs),
      lastHolderId: '',
      lastHolderName: '',
    }
    this.revision++
    this.broadcast()
    return { granted: true, snapshot: this.buildSnapshot() }
  }

  async ReleaseControl(
    request: ReleaseControlRequest,
  ): Promise<ReleaseControlResponse> {
    const expired = this.checkDeadlines()
    if (this.lease.status !== ControlLeaseStatus.HELD) {
      if (expired) this.broadcast()
      return {
        released: false,
        refusedReason: 'no active control lease',
        snapshot: this.buildSnapshot(),
      }
    }
    if (
      this.lease.holderId !== request.holderId ||
      (request.leaseId && request.leaseId !== this.lease.leaseId)
    ) {
      if (expired) this.broadcast()
      const holder = this.lease.holderName || this.lease.holderId || 'operator'
      return {
        released: false,
        refusedReason: `control is held by ${holder}`,
        snapshot: this.buildSnapshot(),
      }
    }
    if (
      this.state !== TimelineRunState.STOPPED &&
      this.state !== TimelineRunState.ESTOP
    ) {
      if (expired) this.broadcast()
      return {
        released: false,
        refusedReason: 'stop or disarm the run before releasing control',
        snapshot: this.buildSnapshot(),
      }
    }
    this.lease = { status: ControlLeaseStatus.AVAILABLE }
    this.revision++
    this.broadcast()
    return { released: true, snapshot: this.buildSnapshot() }
  }

  async SendCommand(request: SendCommandRequest): Promise<SendCommandResponse> {
    if (request.command === RunCommandKind.CHECK_READINESS) {
      const resp = await this.CheckReadiness({
        holderId: request.holderId,
        leaseId: request.leaseId,
        outputIds: request.outputIds,
      })
      return {
        accepted: resp.ready,
        refusedReason: resp.refusedReason,
        snapshot: resp.snapshot,
      }
    }
    const expired = this.checkDeadlines()
    const [accepted, refusedReason] = this.applyCommand(request)
    if (accepted) {
      this.revision++
      this.broadcast()
    } else if (expired) {
      this.broadcast()
    }
    return {
      accepted,
      refusedReason,
      snapshot: this.buildSnapshot(),
    }
  }

  async ReportOutput(
    request: ReportOutputRequest,
  ): Promise<ReportOutputResponse> {
    const id = request.outputId ?? ''
    if (!id) throw new Error('output_id is required')
    this.checkDeadlines()
    const existing = this.outputs.get(id)
    const status = request.status ?? OutputReportStatus.UNKNOWN
    this.outputs.set(id, {
      outputId: id,
      name: request.name || existing?.name || id,
      status,
      detail: request.detail ?? '',
      reportedAtUnixMs:
        status === OutputReportStatus.UNKNOWN ? 0n : BigInt(this.nowMs),
    })
    if (status === OutputReportStatus.UNKNOWN) {
      this.outputsLostPending = true
      if (
        this.state === TimelineRunState.ARMED ||
        this.state === TimelineRunState.RUNNING ||
        this.state === TimelineRunState.HOLDING
      ) {
        const targets = [...this.armedOutputIds]
        this.resetPlayhead()
        this.boundsLoaded = false
        this.armedOutputIds = []
        this.state = TimelineRunState.STOPPED
        this.dispatchStop(targets, 'stop', false)
      }
    } else if (!this.readinessRequired && this.allOutputsReported()) {
      this.outputsLostPending = false
    }
    this.revision++
    this.broadcast()
    return { snapshot: this.buildSnapshot() }
  }

  async CheckReadiness(
    request: CheckReadinessRequest,
  ): Promise<CheckReadinessResponse> {
    // Enforce lease authority and stopped/estop phase before probing outputs.
    const expired = this.checkDeadlines()
    const leaseErr = this.checkLeaseAuthority(request.holderId, request.leaseId)
    if (leaseErr) {
      if (expired) this.broadcast()
      return {
        ready: false,
        refusedReason: leaseErr,
        snapshot: this.buildSnapshot(),
      }
    }
    if (
      this.state !== TimelineRunState.STOPPED &&
      this.state !== TimelineRunState.ESTOP
    ) {
      if (expired) this.broadcast()
      return {
        ready: false,
        refusedReason: 'stop or disarm the run before checking readiness',
        snapshot: this.buildSnapshot(),
      }
    }

    // Probe registered output sinks and promote stopped outputs without sinks.
    const ids =
      request.outputIds && request.outputIds.length > 0
        ? [...new Set(request.outputIds)].sort()
        : [...this.outputs.keys()].sort()
    for (const id of ids) {
      const sink = this.outputSinks.get(id)
      const entry = this.ensureOutput(id)
      if (sink?.onCheckReadiness) {
        const res = sink.onCheckReadiness()
        if (res.confirmed) {
          entry.status = OutputReportStatus.CONFIRMED
          entry.detail = res.detail || 'Ready'
          entry.reportedAtUnixMs = BigInt(this.nowMs)
        } else {
          entry.status = OutputReportStatus.UNKNOWN
          entry.detail = res.detail || 'Readiness check unconfirmed'
          entry.reportedAtUnixMs = 0n
        }
      } else if (entry.status === OutputReportStatus.STOPPED) {
        entry.status = OutputReportStatus.CONFIRMED
        entry.detail = 'Ready'
        entry.reportedAtUnixMs = BigInt(this.nowMs)
      }
    }

    // Clear readinessRequired only once every tracked output is known.
    const ready = this.allOutputsReported()
    if (ready) {
      this.readinessRequired = false
      this.outputsLostPending = false
    } else {
      this.readinessRequired = true
    }
    this.revision++
    this.broadcast()
    return {
      ready,
      refusedReason: ready
        ? ''
        : 'readiness check failed; outputs still unknown',
      snapshot: this.buildSnapshot(),
    }
  }

  private checkLeaseAuthority(
    holderId: string | undefined,
    leaseId: string | undefined,
  ): string {
    if (this.lease.status === ControlLeaseStatus.LOST) {
      return 'control lease lost; acquire control and wait for outputs to report'
    }
    if (this.lease.status !== ControlLeaseStatus.HELD) {
      return 'control lease required'
    }
    if (!holderId || holderId !== this.lease.holderId) {
      const holder = this.lease.holderName || this.lease.holderId || 'operator'
      return `control is held by ${holder}`
    }
    if (leaseId && leaseId !== this.lease.leaseId) {
      return 'control lease expired or superseded'
    }
    return ''
  }

  private applyCommand(request: SendCommandRequest): [boolean, string] {
    // E-stop bypasses control lease checks in live phases.
    if (request.command === RunCommandKind.ESTOP) {
      if (
        this.state === TimelineRunState.ARMED ||
        this.state === TimelineRunState.RUNNING ||
        this.state === TimelineRunState.HOLDING
      ) {
        const targets = [...this.armedOutputIds]
        this.timelineNs = this.currentTimelineNs()
        this.playheadRunning = false
        this.armedOutputIds = []
        this.clearGate()
        this.state = TimelineRunState.ESTOP
        this.estopLatched = true
        this.estopReason = request.reason || 'E-stop pressed'
        this.dispatchStop(targets, 'estop', true)
        return [true, '']
      }
      return [false, 'E-stop applies only while armed, running, or holding']
    }

    // Require active control lease matching caller.
    const leaseErr = this.checkLeaseAuthority(request.holderId, request.leaseId)
    if (leaseErr) return [false, leaseErr]

    switch (request.command) {
      case RunCommandKind.SIMULATE: {
        if (this.estopLatched || this.state !== TimelineRunState.STOPPED) {
          return [false, 'invalid transition']
        }
        this.resetPlayhead()
        this.state = TimelineRunState.SIMULATING
        this.replayMode = false
        this.armedOutputIds = []
        this.safetyVerified = true
        if (this.loopEnabled && this.loopEndNs > this.loopStartNs) {
          this.timelineNs = this.loopStartNs
        }
        this.playheadStartedMs = this.nowMs
        this.playheadRunning = this.model.durationNs > 0
        return [true, '']
      }

      case RunCommandKind.REPLAY: {
        if (
          this.estopLatched ||
          (this.state !== TimelineRunState.STOPPED &&
            this.state !== TimelineRunState.SIMULATING)
        ) {
          return [false, 'replay is only allowed while stopped or simulating']
        }
        if (request.loopEnabled) {
          const loopErr = this.setLoopRange(
            true,
            Number(request.loopStartNs ?? 0n),
            Number(request.loopEndNs ?? 0n),
          )
          if (loopErr) return [false, loopErr]
        }
        let startNs = Math.max(
          0,
          Math.min(Number(request.timelineNs ?? 0n), this.model.durationNs),
        )
        if (
          this.loopEnabled &&
          (startNs < this.loopStartNs || startNs >= this.loopEndNs)
        ) {
          startNs = this.loopStartNs
        }
        this.resetPlayhead()
        this.state = TimelineRunState.SIMULATING
        this.replayMode = true
        this.armedOutputIds = []
        this.safetyVerified = true
        this.timelineNs = startNs
        this.playheadStartedMs = this.nowMs
        this.playheadRunning = this.model.durationNs > 0
        return [true, '']
      }

      case RunCommandKind.SET_LOOP: {
        if (this.state === TimelineRunState.ESTOP) {
          return [false, 'cannot configure loop while E-stop is latched']
        }
        const loopErr = this.setLoopRange(
          !!request.loopEnabled,
          Number(request.loopStartNs ?? 0n),
          Number(request.loopEndNs ?? 0n),
        )
        if (loopErr) return [false, loopErr]
        if (this.loopEnabled && this.state === TimelineRunState.SIMULATING) {
          const pos = this.currentTimelineNs()
          if (pos < this.loopStartNs || pos >= this.loopEndNs) {
            this.timelineNs = this.loopStartNs
            this.playheadStartedMs = this.nowMs
          }
        }
        return [true, '']
      }

      case RunCommandKind.ARM: {
        if (this.readinessRequired || !this.outputsKnown()) {
          return [
            false,
            'readiness check required before rearming; outputs unknown',
          ]
        }
        if (
          this.estopLatched ||
          this.state !== TimelineRunState.STOPPED ||
          !this.hasSafetyBounds
        ) {
          return [false, 'cannot arm']
        }
        const targets = this.resolveArmTargets(request.outputIds)
        if (!targets) {
          return [false, 'unknown target output']
        }
        this.resetPlayhead()
        this.state = TimelineRunState.ARMED
        this.boundsLoaded = true
        this.safetyVerified = true
        this.replayMode = false
        this.loopCount = 0n
        this.armedOutputIds = targets
        this.dispatchLive(targets, 'arm', 0)
        return [true, '']
      }

      case RunCommandKind.DISARM: {
        if (this.state !== TimelineRunState.ARMED) {
          return [false, 'run is not armed']
        }
        const targets = [...this.armedOutputIds]
        this.resetPlayhead()
        this.boundsLoaded = false
        this.armedOutputIds = []
        this.state = TimelineRunState.STOPPED
        this.dispatchStop(targets, 'stop', true)
        return [true, '']
      }

      case RunCommandKind.PLAY: {
        if (this.readinessRequired || !this.outputsKnown()) {
          return [
            false,
            'readiness check required before playing; outputs unknown',
          ]
        }
        if (this.estopLatched || this.state !== TimelineRunState.ARMED) {
          return [false, 'cannot play']
        }
        this.state = TimelineRunState.RUNNING
        this.playheadStartedMs = this.nowMs
        this.playheadRunning = true
        this.dispatchLive(this.armedOutputIds, 'play', this.timelineNs)
        return [true, '']
      }

      case RunCommandKind.HOLD: {
        const pos =
          request.timelineNs && request.timelineNs > 0n
            ? Math.min(Number(request.timelineNs), this.model.durationNs)
            : this.currentTimelineNs()
        if (this.state === TimelineRunState.SIMULATING && !this.hasGateHold) {
          this.timelineNs = pos
          this.playheadRunning = false
          this.hasGateHold = true
          this.holdingSegmentId = request.gateSegmentId ?? ''
          this.holdingGateLabel = request.gateLabel || 'Operator hold'
          this.holdingAtNs = pos
          return [true, '']
        }
        if (this.state === TimelineRunState.RUNNING) {
          this.timelineNs = pos
          this.playheadRunning = false
          this.state = TimelineRunState.HOLDING
          this.hasGateHold = true
          this.holdingSegmentId = request.gateSegmentId ?? ''
          this.holdingGateLabel = request.gateLabel || 'Operator hold'
          this.holdingAtNs = pos
          this.dispatchLive(this.armedOutputIds, 'hold', pos)
          return [true, '']
        }
        return [false, 'cannot hold']
      }

      case RunCommandKind.GO: {
        if (this.state === TimelineRunState.SIMULATING && this.hasGateHold) {
          if (this.holdingSegmentId) this.released.add(this.holdingSegmentId)
          this.clearGate()
          this.playheadStartedMs = this.nowMs
          this.playheadRunning = this.model.durationNs > 0
          return [true, '']
        }
        if (this.state === TimelineRunState.HOLDING) {
          if (this.readinessRequired || !this.outputsKnown()) {
            return [
              false,
              'readiness check required before resuming; outputs unknown',
            ]
          }
          if (this.holdingSegmentId) this.released.add(this.holdingSegmentId)
          this.clearGate()
          this.state = TimelineRunState.RUNNING
          this.playheadStartedMs = this.nowMs
          this.playheadRunning = true
          this.dispatchLive(this.armedOutputIds, 'play', this.timelineNs)
          return [true, '']
        }
        return [false, 'cannot release gate']
      }

      case RunCommandKind.STOP: {
        if (this.state === TimelineRunState.SIMULATING) {
          this.resetPlayhead()
          this.replayMode = false
          this.state = TimelineRunState.STOPPED
          return [true, '']
        }
        if (
          this.state === TimelineRunState.RUNNING ||
          this.state === TimelineRunState.HOLDING
        ) {
          const targets = [...this.armedOutputIds]
          this.resetPlayhead()
          this.boundsLoaded = false
          this.armedOutputIds = []
          this.state = TimelineRunState.STOPPED
          this.dispatchStop(targets, 'stop', true)
          return [true, '']
        }
        return [false, 'cannot stop']
      }

      case RunCommandKind.CLEAR_ESTOP: {
        if (this.readinessRequired || !this.outputsKnown()) {
          return [
            false,
            'readiness check required before clearing E-stop; outputs unknown',
          ]
        }
        if (!this.estopLatched || this.state !== TimelineRunState.ESTOP) {
          return [false, 'E-stop is not latched']
        }
        this.estopLatched = false
        this.estopReason = ''
        this.boundsLoaded = false
        this.armedOutputIds = []
        this.resetPlayhead()
        this.state = TimelineRunState.STOPPED
        return [true, '']
      }

      case RunCommandKind.SEEK: {
        if (
          this.estopLatched ||
          (this.state !== TimelineRunState.STOPPED &&
            this.state !== TimelineRunState.SIMULATING)
        ) {
          return [false, 'cannot seek']
        }
        this.timelineNs = Math.max(
          0,
          Math.min(Number(request.timelineNs ?? 0n), this.model.durationNs),
        )
        this.playheadStartedMs = this.nowMs
        return [true, '']
      }

      default:
        return [false, 'unknown command']
    }
  }

  private resolveArmTargets(requested: string[] | undefined): string[] | null {
    if (!requested || requested.length === 0) {
      if (this.activeTrackIds.length > 0) return [...this.activeTrackIds]
      return [...this.outputs.keys()].sort()
    }
    const targets = [...new Set(requested.filter(Boolean))].sort()
    if (targets.length === 0) return null
    for (const id of targets) {
      if (!this.outputs.has(id) && !this.outputSinks.has(id)) return null
      this.ensureOutput(id)
    }
    return targets
  }

  private dispatchLive(
    targets: readonly string[],
    kind: 'arm' | 'play' | 'hold',
    timelineNs: number,
  ) {
    for (const id of targets) {
      this.outputSinks.get(id)?.onLiveCommand?.(kind, timelineNs)
    }
  }

  private dispatchStop(
    targets: readonly string[],
    kind: 'stop' | 'estop',
    recordStatus: boolean,
  ) {
    let anyUnconfirmed = false
    for (const id of targets) {
      const sink = this.outputSinks.get(id)
      if (!sink?.onStop) continue
      const res = sink.onStop(kind)
      if (!recordStatus) continue
      const entry = this.ensureOutput(id)
      if (res.confirmed) {
        entry.status = OutputReportStatus.STOPPED
        entry.detail = res.detail || 'Stopped'
        entry.reportedAtUnixMs = BigInt(this.nowMs)
      } else {
        entry.status = OutputReportStatus.UNKNOWN
        entry.detail =
          res.detail || 'Stop unconfirmed; readiness check required'
        entry.reportedAtUnixMs = 0n
        anyUnconfirmed = true
      }
    }
    if (recordStatus && anyUnconfirmed) {
      this.readinessRequired = true
      this.outputsLostPending = true
    }
  }

  private ensureOutput(id: string): OutputStatus {
    let entry = this.outputs.get(id)
    if (!entry) {
      entry = {
        outputId: id,
        name: id,
        status: OutputReportStatus.CONFIRMED,
        detail: 'Ready',
      }
      this.outputs.set(id, entry)
    }
    return entry
  }

  private setLoopRange(
    enabled: boolean,
    startNs: number,
    endNs: number,
  ): string {
    if (!enabled) {
      this.loopEnabled = false
      this.loopStartNs = 0
      this.loopEndNs = 0
      this.loopCount = 0n
      return ''
    }
    let resolvedEnd = endNs
    if (resolvedEnd === 0 && this.model.durationNs > startNs) {
      resolvedEnd = this.model.durationNs
    }
    if (this.model.durationNs > 0) {
      resolvedEnd = Math.min(resolvedEnd, this.model.durationNs)
    }
    if (resolvedEnd <= startNs) {
      return 'loop_end_ns must be greater than loop_start_ns'
    }
    if (this.loopStartNs !== startNs || this.loopEndNs !== resolvedEnd) {
      this.loopCount = 0n
    }
    this.loopEnabled = true
    this.loopStartNs = startNs
    this.loopEndNs = resolvedEnd
    return ''
  }

  private checkDeadlines(): boolean {
    if (
      this.lease.status === ControlLeaseStatus.HELD &&
      this.lease.expiresAtUnixMs !== undefined &&
      BigInt(this.nowMs) >= this.lease.expiresAtUnixMs
    ) {
      const targets = [...this.armedOutputIds]
      this.lease = {
        status: ControlLeaseStatus.LOST,
        lastHolderId: this.lease.holderId,
        lastHolderName: this.lease.holderName,
      }
      this.playheadRunning = false
      this.replayMode = false
      this.armedOutputIds = []
      this.clearGate()
      if (this.state !== TimelineRunState.ESTOP) {
        this.resetPlayhead()
        this.boundsLoaded = false
        this.state = TimelineRunState.STOPPED
      }
      this.outputsLostPending = true
      for (const out of this.outputs.values()) {
        out.status = OutputReportStatus.UNKNOWN
        out.detail = 'Control lease lost; waiting for output report'
        out.reportedAtUnixMs = 0n
      }
      if (targets.length > 0) {
        this.dispatchStop(targets, 'stop', false)
      }
      this.revision++
      return true
    }

    if (!this.playheadRunning) return false
    const rawPos = this.rawTimelineNs()
    if (!(this.state === TimelineRunState.SIMULATING && this.replayMode)) {
      const stop = nextStop(this.model, [...this.released], this.timelineNs)
      if (
        stop.gate &&
        rawPos >= stop.atNs &&
        (!this.loopEnabled || stop.atNs < this.loopEndNs)
      ) {
        this.timelineNs = stop.atNs
        this.playheadRunning = false
        this.hasGateHold = true
        this.holdingSegmentId = stop.gate.segmentId
        this.holdingGateLabel = stop.gate.label
        this.holdingAtNs = stop.atNs
        this.holdingReason = GateHoldReason.OPERATOR
        this.holdingPortName = ''
        if (this.state === TimelineRunState.RUNNING) {
          this.state = TimelineRunState.HOLDING
          this.dispatchLive(this.armedOutputIds, 'hold', stop.atNs)
        }
        this.revision++
        return true
      }
    }
    if (
      this.loopEnabled &&
      this.loopEndNs > this.loopStartNs &&
      rawPos >= this.loopEndNs
    ) {
      const span = this.loopEndNs - this.loopStartNs
      if (this.state === TimelineRunState.SIMULATING) {
        const laps = BigInt(Math.floor((rawPos - this.loopStartNs) / span))
        this.timelineNs = this.loopStartNs + ((rawPos - this.loopStartNs) % span)
        this.playheadStartedMs = this.nowMs
        this.loopCount += laps
      } else {
        this.timelineNs = this.loopStartNs
        this.playheadStartedMs = this.nowMs
        this.playheadRunning = true
        this.loopCount += 1n
      }
      for (const gate of this.model.gates) {
        if (gate.atNs >= this.loopStartNs) {
          this.released.delete(gate.segmentId)
        }
      }
      this.revision++
      return true
    }
    if (this.model.durationNs > 0 && rawPos >= this.model.durationNs) {
      const targets = [...this.armedOutputIds]
      const wasLive = this.state === TimelineRunState.RUNNING
      this.resetPlayhead()
      this.replayMode = false
      this.armedOutputIds = []
      this.state = TimelineRunState.STOPPED
      if (wasLive) {
        this.boundsLoaded = false
        this.dispatchStop(targets, 'stop', true)
      }
      this.revision++
      return true
    }
    return false
  }

  private rawTimelineNs(): number {
    if (!this.playheadRunning) return this.timelineNs
    const elapsedNs = Math.max(0, this.nowMs - this.playheadStartedMs) * 1e6
    return this.timelineNs + elapsedNs
  }

  private currentTimelineNs(): number {
    const raw = this.rawTimelineNs()
    if (
      this.playheadRunning &&
      this.state === TimelineRunState.SIMULATING &&
      this.loopEnabled &&
      this.loopEndNs > this.loopStartNs &&
      raw >= this.loopEndNs
    ) {
      const span = this.loopEndNs - this.loopStartNs
      return this.loopStartNs + ((raw - this.loopStartNs) % span)
    }
    return this.model.durationNs > 0
      ? Math.min(this.model.durationNs, raw)
      : raw
  }

  private outputsKnown(): boolean {
    return (
      !this.outputsLostPending &&
      !this.readinessRequired &&
      this.allOutputsReported()
    )
  }

  private allOutputsReported(): boolean {
    for (const out of this.outputs.values()) {
      if (
        out.status !== OutputReportStatus.CONFIRMED &&
        out.status !== OutputReportStatus.STOPPED
      ) {
        return false
      }
    }
    return true
  }

  private clearGate() {
    this.hasGateHold = false
    this.holdingSegmentId = ''
    this.holdingGateLabel = ''
    this.holdingAtNs = 0
    this.holdingReason = GateHoldReason.UNKNOWN
    this.holdingPortName = ''
  }

  private resetPlayhead() {
    this.timelineNs = 0
    this.playheadRunning = false
    this.clearGate()
    this.released.clear()
  }

  private buildSnapshot(): RunSnapshot {
    const outputs = [...this.outputs.values()]
      .sort((a, b) => (a.outputId ?? '').localeCompare(b.outputId ?? ''))
      .map((o) => ({ ...o }))
    return {
      revision: this.revision,
      state: this.state,
      boundsLoaded: this.boundsLoaded,
      safetyVerified: this.safetyVerified,
      actuatorsMoving: this.state === TimelineRunState.RUNNING,
      estopLatched: this.estopLatched,
      estopReason: this.estopReason,
      timelineNs: BigInt(Math.round(this.currentTimelineNs())),
      playheadRunning: this.playheadRunning,
      holdingSegmentId: this.holdingSegmentId,
      holdingGateLabel: this.holdingGateLabel,
      holdingAtNs: BigInt(Math.round(this.holdingAtNs)),
      hasGateHold: this.hasGateHold,
      releasedGateIds: [...this.released].sort(),
      lease: { ...this.lease },
      outputsKnown: this.outputsKnown(),
      outputs,
      updatedAtUnixMs: BigInt(this.nowMs),
      armedOutputIds: [...this.armedOutputIds],
      readinessRequired: this.readinessRequired,
      replayMode: this.replayMode,
      loopEnabled: this.loopEnabled,
      loopStartNs: BigInt(Math.round(this.loopStartNs)),
      loopEndNs: BigInt(Math.round(this.loopEndNs)),
      holdingReason: this.holdingReason,
      holdingPortName: this.holdingPortName,
      loopCount: this.loopCount,
    }
  }

  private broadcast() {
    const snap = this.buildSnapshot()
    for (const watcher of this.watchers) watcher(snap)
  }
}
