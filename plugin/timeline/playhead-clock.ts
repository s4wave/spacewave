// FrameScheduler is the display-frame clock the playhead runs on: the
// browser's requestAnimationFrame and performance.now, or a test's stand-in.
export interface FrameScheduler {
  request(callback: () => void): number
  cancel(id: number): void
  now(): number
}

// browserFrames schedules on the browser's display frames.
const browserFrames: FrameScheduler = {
  request: (callback) => requestAnimationFrame(callback),
  cancel: (id) => cancelAnimationFrame(id),
  now: () => performance.now(),
}

// NS_PER_MS is one millisecond in nanoseconds.
const NS_PER_MS = 1_000_000

// PlayheadClock holds a timeline playhead outside React. While it runs it
// ticks once per display frame, so the viewer moves the playhead and the
// timecode readout through refs without rendering; React renders only when
// the run's state changes. A limit stops the clock exactly at a gate or the
// end and reports reaching it once.
export class PlayheadClock {
  private origin = 0
  private since = 0
  private running = false
  private limit = Infinity
  private onLimit: (() => void) | null = null
  private loop: { startNs: number; endNs: number } | null = null
  private frame = 0
  private readonly tickListeners = new Set<() => void>()

  // frames is the display-frame clock the playhead advances on.
  constructor(private readonly frames: FrameScheduler = browserFrames) {}

  // subscribeTicks calls onTick on each display frame while running and after
  // each play, pause, or seek. It returns the unsubscribe function.
  readonly subscribeTicks = (onTick: () => void) => {
    this.tickListeners.add(onTick)
    return () => {
      this.tickListeners.delete(onTick)
    }
  }

  // time returns the playhead in nanoseconds, wrapping inside the active loop
  // interval or stopping at the limit.
  time(): number {
    if (!this.running) return this.origin
    const elapsed = (this.frames.now() - this.since) * NS_PER_MS
    const pos = this.origin + elapsed
    if (pos >= this.limit) {
      return this.limit
    }
    if (
      this.loop &&
      this.loop.endNs > this.loop.startNs &&
      pos >= this.loop.endNs
    ) {
      const span = this.loop.endNs - this.loop.startNs
      return this.loop.startNs + ((pos - this.loop.startNs) % span)
    }
    return pos
  }

  // isRunning reports whether the playhead advances.
  isRunning(): boolean {
    return this.running
  }

  // play starts the playhead advancing from where it is. The first frame
  // checks the limit, so a limit at the playhead stops it on that frame.
  play() {
    if (this.running) return
    this.since = this.frames.now()
    this.running = true
    this.schedule()
    this.notify()
  }

  // pause stops the playhead where it is.
  pause() {
    if (!this.running) return
    this.origin = this.time()
    this.running = false
    this.cancel()
    this.notify()
  }

  // seek moves the playhead to atNs, clamped at zero, without changing
  // whether it runs.
  seek(atNs: number) {
    this.origin = Math.max(0, atNs)
    this.since = this.frames.now()
    this.notify()
  }

  // setLimit stops a running playhead at atNs and then calls onReach once.
  // A null onReach clears the limit.
  setLimit(atNs: number, onReach: (() => void) | null) {
    this.limit = onReach ? atNs : Infinity
    this.onLimit = onReach
  }

  // setLoop configures a live wraparound interval [startNs, endNs) or clears
  // it when null.
  setLoop(range: { startNs: bigint; endNs: bigint } | null): void {
    if (!range || range.endNs <= range.startNs) {
      this.loop = null
      return
    }
    this.loop = {
      startNs: Number(range.startNs),
      endNs: Number(range.endNs),
    }
  }

  // dispose stops the frame loop and drops every listener.
  dispose() {
    this.cancel()
    this.running = false
    this.onLimit = null
    this.tickListeners.clear()
  }

  // tick advances one display frame, stopping at the limit.
  private readonly tick = () => {
    // Stop exactly at the limit and report it after the last tick.
    this.frame = 0
    if (!this.running) return
    const now = this.frames.now()
    const elapsed = (now - this.since) * NS_PER_MS
    const pos = this.origin + elapsed
    if (pos >= this.limit) {
      this.origin = this.limit
      this.running = false
      this.notify()
      const reach = this.onLimit
      this.onLimit = null
      reach?.()
      return
    }
    if (
      this.loop &&
      this.loop.endNs > this.loop.startNs &&
      pos >= this.loop.endNs
    ) {
      const span = this.loop.endNs - this.loop.startNs
      this.origin = this.loop.startNs + ((pos - this.loop.startNs) % span)
      this.since = now
      this.schedule()
      this.notify()
      return
    }

    // Move the playhead and wait for the next frame.
    this.schedule()
    this.notify()
  }

  // schedule requests the next frame.
  private schedule() {
    if (!this.frame) this.frame = this.frames.request(this.tick)
  }

  // cancel drops the requested frame.
  private cancel() {
    if (this.frame) this.frames.cancel(this.frame)
    this.frame = 0
  }

  // notify calls every tick listener.
  private notify() {
    for (const listener of this.tickListeners) listener()
  }
}
