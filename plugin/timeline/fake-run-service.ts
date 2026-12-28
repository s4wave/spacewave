import {
  ControlLeaseStatus,
  OutputReportStatus,
  RunCommandKind,
  TimelineRunState,
  type AcquireControlRequest,
  type AcquireControlResponse,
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

// FakeTimelineRunService is a deterministic in-memory stand-in for the Go
// RunService used in Vitest tests. It mirrors the service-owned state chart,
// single control lease with holder and expiry, second-holder refusal, and
// lost-lease unknown-output tracking across multiple concurrent watchers.
export class FakeTimelineRunService implements TimelineRunClient {
  private readonly model: TimelineModel
  private readonly hasSafetyBounds: boolean
  private readonly defaultTtlMs: number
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
  private holdingSegmentId = ''
  private holdingGateLabel = ''
  private holdingAtNs = 0
  private hasGateHold = false
  private readonly released = new Set<string>()
  private lease: ControlLease = { status: ControlLeaseStatus.AVAILABLE }
  private readonly outputs = new Map<string, OutputStatus>()
  private outputsLostPending = false
  private readonly watchers = new Set<(snap: RunSnapshot) => void>()

  constructor(
    timeline: Timeline,
    options: { nowMs?: number; defaultTtlMs?: number } = {},
  ) {
    this.model = buildTimelineModel(timeline)
    this.hasSafetyBounds = !!timeline.safetyBounds
    this.nowMs = options.nowMs ?? 1_700_000_000_000
    this.defaultTtlMs = options.defaultTtlMs ?? 15_000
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

  // advanceTime moves the synthetic service clock forward by ms, enforcing
  // lease expiry and playhead gate or timeline-end transitions.
  advanceTime(ms: number) {
    this.nowMs += ms
    if (this.checkDeadlines()) {
      this.broadcast()
    }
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
        this.resetPlayhead()
        this.state = TimelineRunState.STOPPED
      }
    } else if (this.allOutputsReported()) {
      this.outputsLostPending = false
    }
    this.revision++
    this.broadcast()
    return { snapshot: this.buildSnapshot() }
  }

  private applyCommand(request: SendCommandRequest): [boolean, string] {
    // E-stop bypasses control lease checks in live phases.
    if (request.command === RunCommandKind.ESTOP) {
      if (
        this.state === TimelineRunState.ARMED ||
        this.state === TimelineRunState.RUNNING ||
        this.state === TimelineRunState.HOLDING
      ) {
        this.timelineNs = this.currentTimelineNs()
        this.playheadRunning = false
        this.clearGate()
        this.state = TimelineRunState.ESTOP
        this.estopLatched = true
        this.estopReason = request.reason || 'E-stop pressed'
        return [true, '']
      }
      return [false, 'E-stop applies only while armed, running, or holding']
    }

    // Require active control lease matching caller.
    if (this.lease.status === ControlLeaseStatus.LOST) {
      return [
        false,
        'control lease lost; acquire control and wait for outputs to report',
      ]
    }
    if (this.lease.status !== ControlLeaseStatus.HELD) {
      return [false, 'control lease required']
    }
    if (!request.holderId || request.holderId !== this.lease.holderId) {
      const holder = this.lease.holderName || this.lease.holderId || 'operator'
      return [false, `control is held by ${holder}`]
    }
    if (request.leaseId && request.leaseId !== this.lease.leaseId) {
      return [false, 'control lease expired or superseded']
    }

    switch (request.command) {
      case RunCommandKind.SIMULATE:
        if (this.estopLatched || this.state !== TimelineRunState.STOPPED) {
          return [false, 'invalid transition']
        }
        this.resetPlayhead()
        this.state = TimelineRunState.SIMULATING
        this.safetyVerified = true
        this.playheadStartedMs = this.nowMs
        this.playheadRunning = this.model.durationNs > 0
        return [true, '']

      case RunCommandKind.ARM:
        if (!this.outputsKnown()) {
          return [
            false,
            'outputs are unknown after lease loss; wait for outputs to report',
          ]
        }
        if (
          this.estopLatched ||
          this.state !== TimelineRunState.STOPPED ||
          !this.hasSafetyBounds
        ) {
          return [false, 'cannot arm']
        }
        this.resetPlayhead()
        this.state = TimelineRunState.ARMED
        this.boundsLoaded = true
        this.safetyVerified = true
        return [true, '']

      case RunCommandKind.DISARM:
        if (this.state !== TimelineRunState.ARMED) {
          return [false, 'run is not armed']
        }
        this.resetPlayhead()
        this.state = TimelineRunState.STOPPED
        return [true, '']

      case RunCommandKind.PLAY:
        if (!this.outputsKnown()) {
          return [
            false,
            'outputs are unknown after lease loss; wait for outputs to report',
          ]
        }
        if (this.estopLatched || this.state !== TimelineRunState.ARMED) {
          return [false, 'cannot play']
        }
        this.state = TimelineRunState.RUNNING
        this.playheadStartedMs = this.nowMs
        this.playheadRunning = true
        return [true, '']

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
          return [true, '']
        }
        return [false, 'cannot hold']
      }

      case RunCommandKind.GO:
        if (this.state === TimelineRunState.SIMULATING && this.hasGateHold) {
          if (this.holdingSegmentId) this.released.add(this.holdingSegmentId)
          this.clearGate()
          this.playheadStartedMs = this.nowMs
          this.playheadRunning = this.model.durationNs > 0
          return [true, '']
        }
        if (this.state === TimelineRunState.HOLDING) {
          if (!this.outputsKnown()) {
            return [
              false,
              'outputs are unknown after lease loss; wait for outputs to report',
            ]
          }
          if (this.holdingSegmentId) this.released.add(this.holdingSegmentId)
          this.clearGate()
          this.state = TimelineRunState.RUNNING
          this.playheadStartedMs = this.nowMs
          this.playheadRunning = true
          return [true, '']
        }
        return [false, 'cannot release gate']

      case RunCommandKind.STOP:
        if (
          this.state === TimelineRunState.SIMULATING ||
          this.state === TimelineRunState.RUNNING ||
          this.state === TimelineRunState.HOLDING
        ) {
          this.resetPlayhead()
          this.state = TimelineRunState.STOPPED
          return [true, '']
        }
        return [false, 'cannot stop']

      case RunCommandKind.CLEAR_ESTOP:
        if (!this.outputsKnown()) {
          return [
            false,
            'outputs are unknown after lease loss; wait for outputs to report',
          ]
        }
        if (!this.estopLatched || this.state !== TimelineRunState.ESTOP) {
          return [false, 'E-stop is not latched']
        }
        this.estopLatched = false
        this.estopReason = ''
        this.resetPlayhead()
        this.state = TimelineRunState.STOPPED
        return [true, '']

      case RunCommandKind.SEEK:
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

      default:
        return [false, 'unknown command']
    }
  }

  private checkDeadlines(): boolean {
    if (
      this.lease.status === ControlLeaseStatus.HELD &&
      this.lease.expiresAtUnixMs !== undefined &&
      BigInt(this.nowMs) >= this.lease.expiresAtUnixMs
    ) {
      this.lease = {
        status: ControlLeaseStatus.LOST,
        lastHolderId: this.lease.holderId,
        lastHolderName: this.lease.holderName,
      }
      this.playheadRunning = false
      this.clearGate()
      if (this.state !== TimelineRunState.ESTOP) {
        this.resetPlayhead()
        this.state = TimelineRunState.STOPPED
      }
      this.outputsLostPending = true
      for (const out of this.outputs.values()) {
        out.status = OutputReportStatus.UNKNOWN
        out.detail = 'Control lease lost; waiting for output report'
        out.reportedAtUnixMs = 0n
      }
      this.revision++
      return true
    }

    if (!this.playheadRunning) return false
    const pos = this.currentTimelineNs()
    const stop = nextStop(this.model, [...this.released], this.timelineNs)
    if (stop.gate && pos >= stop.atNs) {
      this.timelineNs = stop.atNs
      this.playheadRunning = false
      this.hasGateHold = true
      this.holdingSegmentId = stop.gate.segmentId
      this.holdingGateLabel = stop.gate.label
      this.holdingAtNs = stop.atNs
      if (this.state === TimelineRunState.RUNNING) {
        this.state = TimelineRunState.HOLDING
      }
      this.revision++
      return true
    }
    if (this.model.durationNs > 0 && pos >= this.model.durationNs) {
      this.resetPlayhead()
      this.state = TimelineRunState.STOPPED
      this.revision++
      return true
    }
    return false
  }

  private currentTimelineNs(): number {
    if (!this.playheadRunning) return this.timelineNs
    const elapsedNs = Math.max(0, this.nowMs - this.playheadStartedMs) * 1e6
    return this.model.durationNs > 0
      ? Math.min(this.model.durationNs, this.timelineNs + elapsedNs)
      : this.timelineNs + elapsedNs
  }

  private outputsKnown(): boolean {
    return !this.outputsLostPending && this.allOutputsReported()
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
    }
  }

  private broadcast() {
    const snap = this.buildSnapshot()
    for (const watcher of this.watchers) watcher(snap)
  }
}
