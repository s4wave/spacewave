import {
  RunCommandKind,
  type AcquireControlRequest,
  type AcquireControlResponse,
  type CheckReadinessRequest,
  type CheckReadinessResponse,
  type GetRunStateRequest,
  type GetRunStateResponse,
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

import { PlayheadClock } from './playhead-clock.js'
import { nextStop, type TimelineModel } from './timeline-model.js'
import {
  initialRun,
  isClockRunning,
  isControlHolder,
  pressCommand,
  runStateFromSnapshot,
  type RunState,
  type TransportPress,
} from './timeline-run.js'

// LeaseTimerHandle identifies one scheduled one-shot lease renewal timer.
export type LeaseTimerHandle = ReturnType<typeof setTimeout>

// LeaseTimerScheduler schedules one-shot deadline timers for renewing an active
// control lease before its expiresAtUnixMs deadline.
export interface LeaseTimerScheduler {
  now(): number
  setTimeout(callback: () => void, delayMs: number): LeaseTimerHandle
  clearTimeout(handle: LeaseTimerHandle): void
}

// defaultLeaseTimers uses the platform's one-shot setTimeout/clearTimeout.
const defaultLeaseTimers: LeaseTimerScheduler = {
  now: () => Date.now(),
  setTimeout: (callback, delayMs) => setTimeout(callback, delayMs),
  clearTimeout: (handle) => clearTimeout(handle),
}

// MIN_RENEW_DELAY_MS prevents zero-millisecond tight renewal loops when a
// service issues a very short lease TTL.
const MIN_RENEW_DELAY_MS = 10

// TimelineRunClient is the narrow RPC surface TimelineTransport uses to send
// requests to and watch the standing TimelineRunService. TimelineRunServiceClient
// implements this interface directly.
export interface TimelineRunClient {
  GetRunState(
    request: GetRunStateRequest,
    abortSignal?: AbortSignal,
  ): Promise<GetRunStateResponse>
  WatchRunState(
    request: WatchRunStateRequest,
    abortSignal?: AbortSignal,
  ): AsyncIterable<WatchRunStateResponse>
  AcquireControl(
    request: AcquireControlRequest,
    abortSignal?: AbortSignal,
  ): Promise<AcquireControlResponse>
  ReleaseControl(
    request: ReleaseControlRequest,
    abortSignal?: AbortSignal,
  ): Promise<ReleaseControlResponse>
  SendCommand(
    request: SendCommandRequest,
    abortSignal?: AbortSignal,
  ): Promise<SendCommandResponse>
  ReportOutput(
    request: ReportOutputRequest,
    abortSignal?: AbortSignal,
  ): Promise<ReportOutputResponse>
  CheckReadiness(
    request: CheckReadinessRequest,
    abortSignal?: AbortSignal,
  ): Promise<CheckReadinessResponse>
}

// TimelineTransportOptions configures viewer identity, playhead clock, and
// one-shot lease renewal timer scheduling for a TimelineTransport.
export interface TimelineTransportOptions {
  holderId: string
  holderName: string
  clock?: PlayheadClock
  leaseTimers?: LeaseTimerScheduler
}

// TimelineTransport watches one standing TimelineRunService and sends control
// lease and transport requests to it. It owns no run state locally: every
// update comes from a service-authored RunSnapshot, while PlayheadClock smoothly
// interpolates display frames between snapshots without re-rendering React.
// While this viewer holds the active control lease, a single one-shot deadline
// timer renews the lease before expiresAtUnixMs and cancels immediately on
// dispose, lease loss, or release.
export class TimelineTransport {
  private run: RunState = initialRun
  private notice: string | null = null
  private disposed = false
  private renewTimer: LeaseTimerHandle | null = null
  private requestedTtlMs: number | undefined = undefined
  private readonly watchAbort = new AbortController()
  private readonly listeners = new Set<() => void>()
  private readonly leaseTimers: LeaseTimerScheduler
  readonly clock: PlayheadClock
  readonly holderId: string
  readonly holderName: string

  // model is the Timeline displayed alongside the service-owned run; client is
  // the standing TimelineRunService client, or null when no runner is attached.
  constructor(
    private model: TimelineModel,
    private readonly client: TimelineRunClient | null,
    options: TimelineTransportOptions,
  ) {
    this.clock = options.clock ?? new PlayheadClock()
    this.leaseTimers = options.leaseTimers ?? defaultLeaseTimers
    this.holderId = options.holderId
    this.holderName = options.holderName
    if (this.client) {
      void this.watchLoop(this.client)
    }
  }

  // subscribe calls onChange after the watched run state or notice changes and
  // returns the unsubscribe function.
  readonly subscribe = (onChange: () => void) => {
    this.listeners.add(onChange)
    return () => {
      this.listeners.delete(onChange)
    }
  }

  // getRun returns the latest service-owned RunState, for useSyncExternalStore.
  readonly getRun = () => this.run

  // getNotice returns the latest refusal or connection notice, or null.
  readonly getNotice = () => this.notice

  // isConnected reports whether this transport has a backing runner client.
  isConnected(): boolean {
    return this.client !== null
  }

  // getModel returns the Timeline displayed with the run.
  getModel(): TimelineModel {
    return this.model
  }

  // setModel replaces the Timeline after an edit and updates local display
  // interpolation limits without changing service run state.
  setModel(model: TimelineModel) {
    if (model === this.model) return
    this.model = model
    this.syncClock()
  }

  // requestControl requests or renews the exclusive control lease on the
  // standing service. It returns whether control was granted.
  async requestControl(ttlMs?: number): Promise<boolean> {
    if (!this.client) {
      this.setNotice('No timeline-runner service is attached to this Timeline')
      return false
    }
    if (ttlMs !== undefined) {
      this.requestedTtlMs = ttlMs
    }
    const targetTtl = ttlMs ?? this.requestedTtlMs
    try {
      const resp = await this.client.AcquireControl(
        {
          holderId: this.holderId,
          holderName: this.holderName,
          ttlMs: targetTtl !== undefined ? BigInt(targetTtl) : undefined,
        },
        this.watchAbort.signal,
      )
      this.applyResponse(
        resp.snapshot,
        resp.granted ? null : resp.refusedReason,
      )
      return !!resp.granted
    } catch (err) {
      this.setNotice(errorMessage(err))
      return false
    }
  }

  // releaseControl voluntarily releases this viewer's active control lease on
  // the standing service and cancels any pending renewal deadline timer.
  async releaseControl(): Promise<boolean> {
    if (!this.client) return false
    this.cancelLeaseRenewal()
    try {
      const resp = await this.client.ReleaseControl(
        {
          holderId: this.holderId,
          leaseId: this.run.lease.leaseId,
        },
        this.watchAbort.signal,
      )
      this.applyResponse(
        resp.snapshot,
        resp.released ? null : resp.refusedReason,
      )
      return !!resp.released
    } catch (err) {
      this.setNotice(errorMessage(err))
      return false
    }
  }

  // press sends a transport button command to the standing service and returns
  // whether the service accepted it.
  async press(press: TransportPress): Promise<boolean> {
    // Reject commands when no runner service is connected or press is inapplicable.
    if (!this.client) {
      this.setNotice('No timeline-runner service is attached to this Timeline')
      return false
    }
    const req = pressCommand(
      this.run,
      press,
      this.clock.time(),
      this.holderId,
      this.run.lease.leaseId,
    )
    if (!req) return false

    // Send the command to the standing service and project its authoritative reply.
    try {
      const resp = await this.client.SendCommand(req, this.watchAbort.signal)
      this.applyResponse(
        resp.snapshot,
        resp.accepted ? null : resp.refusedReason,
      )
      return !!resp.accepted
    } catch (err) {
      this.setNotice(errorMessage(err))
      return false
    }
  }

  // seek sends a playhead seek command to the standing service.
  async seek(atNs: number): Promise<boolean> {
    if (!this.client) return false
    const clamped = Math.max(0, Math.min(atNs, this.model.durationNs))
    try {
      const resp = await this.client.SendCommand(
        {
          holderId: this.holderId,
          leaseId: this.run.lease.leaseId,
          command: RunCommandKind.SEEK,
          timelineNs: BigInt(Math.round(clamped)),
        },
        this.watchAbort.signal,
      )
      this.applyResponse(
        resp.snapshot,
        resp.accepted ? null : resp.refusedReason,
      )
      return !!resp.accepted
    } catch (err) {
      this.setNotice(errorMessage(err))
      return false
    }
  }

  // checkReadiness asks the standing service to probe tracked outputs before
  // rearming after a silent stop or live-run restart.
  async checkReadiness(outputIds?: string[]): Promise<boolean> {
    if (!this.client) {
      this.setNotice('No timeline-runner service is attached to this Timeline')
      return false
    }
    try {
      const resp = await this.client.CheckReadiness(
        {
          holderId: this.holderId,
          leaseId: this.run.lease.leaseId,
          outputIds,
        },
        this.watchAbort.signal,
      )
      this.applyResponse(resp.snapshot, resp.ready ? null : resp.refusedReason)
      return !!resp.ready
    } catch (err) {
      this.setNotice(errorMessage(err))
      return false
    }
  }

  // armOutputs requests ARM for an explicit list of named outputs.
  async armOutputs(outputIds: string[]): Promise<boolean> {
    if (!this.client) {
      this.setNotice('No timeline-runner service is attached to this Timeline')
      return false
    }
    try {
      const resp = await this.client.SendCommand(
        {
          holderId: this.holderId,
          leaseId: this.run.lease.leaseId,
          command: RunCommandKind.ARM,
          outputIds,
        },
        this.watchAbort.signal,
      )
      this.applyResponse(
        resp.snapshot,
        resp.accepted ? null : resp.refusedReason,
      )
      return !!resp.accepted
    } catch (err) {
      this.setNotice(errorMessage(err))
      return false
    }
  }

  // setLoop configures or disables preview or live interval looping.
  async setLoop(
    enabled: boolean,
    startNs: number | bigint = 0,
    endNs: number | bigint = 0,
  ): Promise<boolean> {
    if (!this.client) {
      this.setNotice('No timeline-runner service is attached to this Timeline')
      return false
    }
    const toNs = (value: number | bigint) =>
      typeof value === 'bigint'
        ? value < 0n
          ? 0n
          : value
        : BigInt(Math.max(0, Math.round(value)))
    try {
      const resp = await this.client.SendCommand(
        {
          holderId: this.holderId,
          leaseId: this.run.lease.leaseId,
          command: RunCommandKind.SET_LOOP,
          loopEnabled: enabled,
          loopStartNs: toNs(startNs),
          loopEndNs: toNs(endNs),
        },
        this.watchAbort.signal,
      )
      this.applyResponse(
        resp.snapshot,
        resp.accepted ? null : resp.refusedReason,
      )
      return !!resp.accepted
    } catch (err) {
      this.setNotice(errorMessage(err))
      return false
    }
  }

  // startReplay enters non-live recording replay without touching any output.
  async startReplay(
    atNs = 0,
    loop?: { startNs: number; endNs: number },
  ): Promise<boolean> {
    if (!this.client) {
      this.setNotice('No timeline-runner service is attached to this Timeline')
      return false
    }
    try {
      const resp = await this.client.SendCommand(
        {
          holderId: this.holderId,
          leaseId: this.run.lease.leaseId,
          command: RunCommandKind.REPLAY,
          timelineNs: BigInt(Math.max(0, Math.round(atNs))),
          loopEnabled: !!loop,
          loopStartNs: BigInt(Math.max(0, Math.round(loop?.startNs ?? 0))),
          loopEndNs: BigInt(Math.max(0, Math.round(loop?.endNs ?? 0))),
        },
        this.watchAbort.signal,
      )
      this.applyResponse(
        resp.snapshot,
        resp.accepted ? null : resp.refusedReason,
      )
      return !!resp.accepted
    } catch (err) {
      this.setNotice(errorMessage(err))
      return false
    }
  }

  // dispose aborts the watch stream, cancels any pending lease renewal timer,
  // stops the display clock, and drops all listeners without affecting the
  // service-owned run.
  dispose() {
    this.disposed = true
    this.cancelLeaseRenewal()
    this.watchAbort.abort()
    this.clock.dispose()
    this.listeners.clear()
  }

  // watchLoop subscribes to WatchRunState on client and projects each pushed
  // RunSnapshot until this transport is disposed.
  private async watchLoop(client: TimelineRunClient) {
    try {
      for await (const msg of client.WatchRunState(
        {},
        this.watchAbort.signal,
      )) {
        if (this.disposed) return
        if (msg.snapshot) {
          this.applySnapshot(msg.snapshot)
        }
      }
    } catch (err) {
      if (this.disposed || this.watchAbort.signal.aborted) return
      this.setNotice(errorMessage(err))
    }
  }

  // applyResponse projects a response snapshot and updates the refusal notice.
  private applyResponse(
    snapshot: RunSnapshot | undefined,
    refusedReason: string | null | undefined,
  ) {
    let changed = false
    if (snapshot) {
      changed = this.updateRun(snapshot) || changed
    }
    const nextNotice = refusedReason || null
    if (nextNotice !== this.notice) {
      this.notice = nextNotice
      changed = true
    }
    if (changed) {
      this.notify()
    }
  }

  // applySnapshot applies a pushed watch snapshot.
  private applySnapshot(snapshot: RunSnapshot) {
    if (!this.updateRun(snapshot)) return
    this.notify()
  }

  // updateRun replaces this.run when snapshot has a revision >= current,
  // synchronizes PlayheadClock, and arms or cancels the one-shot lease renewal.
  private updateRun(snapshot: RunSnapshot): boolean {
    const next = runStateFromSnapshot(snapshot)
    if (next.revision < this.run.revision) return false
    this.run = next
    this.clock.seek(next.timelineNs)
    this.syncClock()
    this.scheduleLeaseRenewal()
    return true
  }

  // scheduleLeaseRenewal arms one deadline timer halfway to expiresAtUnixMs
  // while this viewer holds control, and cancels any prior timer otherwise.
  private scheduleLeaseRenewal() {
    this.cancelLeaseRenewal()
    if (
      this.disposed ||
      !this.client ||
      !isControlHolder(this.run, this.holderId) ||
      this.run.lease.expiresAtUnixMs <= 0
    ) {
      return
    }
    const baseMs =
      this.run.updatedAtUnixMs > 0
        ? this.run.updatedAtUnixMs
        : this.leaseTimers.now()
    const remainingMs = Math.max(0, this.run.lease.expiresAtUnixMs - baseMs)
    const delayMs = Math.max(MIN_RENEW_DELAY_MS, Math.floor(remainingMs / 2))
    this.renewTimer = this.leaseTimers.setTimeout(() => {
      this.renewTimer = null
      if (this.disposed || !isControlHolder(this.run, this.holderId)) return
      void this.requestControl()
    }, delayMs)
  }

  // cancelLeaseRenewal clears any pending one-shot renewal timer.
  private cancelLeaseRenewal() {
    if (this.renewTimer === null) return
    this.leaseTimers.clearTimeout(this.renewTimer)
    this.renewTimer = null
  }

  // setNotice updates the refusal or error notice and notifies React.
  private setNotice(message: string | null) {
    if (this.notice === message) return
    this.notice = message
    this.notify()
  }

  // syncClock runs or pauses PlayheadClock to interpolate display frames
  // smoothly while the service reports the playhead advancing. The clock never
  // mutates service run state when reaching a gate or the end.
  private syncClock() {
    const loopRange =
      this.run.loopEnabled && this.run.loopEndNs > this.run.loopStartNs
        ? { startNs: this.run.loopStartNs, endNs: this.run.loopEndNs }
        : null
    this.clock.setLoop(loopRange)
    if (!isClockRunning(this.run)) {
      this.clock.setLimit(Infinity, null)
      this.clock.pause()
      return
    }

    const stop = nextStop(this.model, this.run.released, this.clock.time())
    if (
      loopRange &&
      (this.run.replayMode || !stop.gate || stop.atNs >= Number(loopRange.endNs))
    ) {
      this.clock.setLimit(Infinity, null)
    } else if (this.run.replayMode) {
      this.clock.setLimit(this.model.durationNs, () => {
        // Stop local display interpolation at the end of replay.
      })
    } else {
      this.clock.setLimit(stop.atNs, () => {
        // Stop local display interpolation at the gate/end; the service owns the
        // authoritative transition and pushes the next RunSnapshot on WatchRunState.
      })
    }
    this.clock.play()
  }

  // notify wakes every subscribed React component.
  private notify() {
    for (const listener of this.listeners) listener()
  }
}

// errorMessage extracts a concise message from an unknown thrown value.
function errorMessage(err: unknown): string {
  return err instanceof Error ? err.message : String(err)
}
