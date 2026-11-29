// Clock is the time the Scene shows, SceneEntity.tla's clock: live shows the
// newest poses, and scrub shows the stored history at a time, either paused
// there or playing forward from it in real time.
export type Clock =
  | { kind: 'live' }
  | { kind: 'paused'; at: number }
  | { kind: 'playing'; from: number; since: number }

// ClockEvent moves the clock: a press on the time bar, Play, Pause, Live, or
// playback reaching the end of the stored history.
export type ClockEvent =
  | { kind: 'scrub'; at: number }
  | { kind: 'play'; at: number }
  | { kind: 'pause' }
  | { kind: 'live' }
  | { kind: 'end'; at: number }

// clockTime is the time a scrubbed clock shows at now, in Unix
// milliseconds, or undefined when live. now is the viewer's monotonic clock.
export function clockTime(clock: Clock, now: number): number | undefined {
  switch (clock.kind) {
    case 'live':
      return undefined
    case 'paused':
      return clock.at
    case 'playing':
      return clock.from + (now - clock.since)
  }
}

// reduceClock moves the clock by one event at now. Scrubbing keeps playing
// from the new time if it was playing; Play starts from the shown time, or
// from at when live; the end pauses a playing clock where history ends.
export function reduceClock(clock: Clock, ev: ClockEvent, now: number): Clock {
  switch (ev.kind) {
    case 'scrub':
      return clock.kind === 'playing'
        ? { kind: 'playing', from: ev.at, since: now }
        : { kind: 'paused', at: ev.at }
    case 'play':
      if (clock.kind === 'playing') return clock
      return {
        kind: 'playing',
        from: clock.kind === 'paused' ? clock.at : ev.at,
        since: now,
      }
    case 'pause':
      return clock.kind === 'playing'
        ? { kind: 'paused', at: clockTime(clock, now) ?? 0 }
        : clock
    case 'live':
      return clock.kind === 'live' ? clock : { kind: 'live' }
    case 'end':
      return clock.kind === 'playing' ? { kind: 'paused', at: ev.at } : clock
  }
}

// SceneClock holds the clock outside React. While it plays it ticks once per
// display frame, so the canvas moves markers without React rendering; React
// renders only when the clock's state changes.
export class SceneClock {
  private clock: Clock = { kind: 'live' }
  private readonly stateListeners = new Set<() => void>()
  private readonly tickListeners = new Set<() => void>()
  private frame = 0

  // through returns where the stored history ends, where playing pauses.
  constructor(
    private readonly through: () => number,
    private readonly now: () => number = () => performance.now(),
  ) {}

  // subscribeState calls onChange after the clock's state changes.
  readonly subscribeState = (onChange: () => void) => {
    this.stateListeners.add(onChange)
    return () => {
      this.stateListeners.delete(onChange)
    }
  }

  // subscribeTicks calls onTick on each display frame while playing, and
  // after each state change.
  readonly subscribeTicks = (onTick: () => void) => {
    this.tickListeners.add(onTick)
    return () => {
      this.tickListeners.delete(onTick)
    }
  }

  // getState is the clock's state, for useSyncExternalStore.
  readonly getState = () => this.clock

  // time is the shown time, or undefined when live.
  time(): number | undefined {
    return clockTime(this.clock, this.now())
  }

  // dispatch applies one event.
  dispatch(ev: ClockEvent) {
    const next = reduceClock(this.clock, ev, this.now())
    if (next === this.clock) return
    this.clock = next
    cancelAnimationFrame(this.frame)
    this.frame = 0
    if (next.kind === 'playing') this.frame = requestAnimationFrame(this.tick)
    for (const listener of this.stateListeners) listener()
    for (const listener of this.tickListeners) listener()
  }

  // dispose stops playback's frame loop.
  dispose() {
    cancelAnimationFrame(this.frame)
    this.frame = 0
  }

  // tick moves a playing clock one display frame, pausing it at the end of
  // the stored history.
  private readonly tick = () => {
    this.frame = 0
    const t = this.time()
    if (t === undefined) return
    const end = this.through()
    if (t >= end) {
      this.dispatch({ kind: 'end', at: end })
      return
    }
    this.frame = requestAnimationFrame(this.tick)
    for (const listener of this.tickListeners) listener()
  }
}
