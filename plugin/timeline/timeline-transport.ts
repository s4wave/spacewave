import { PlayheadClock } from './playhead-clock.js'
import {
  initialRun,
  isClockRunning,
  pressEvent,
  reduceRun,
  type RunEvent,
  type RunState,
  type TransportPress,
} from './timeline-run.js'
import { nextStop, type TimelineModel } from './timeline-model.js'

// TimelineTransport runs one Timeline: the run state TimelineRun.tla
// specifies and the playhead clock that state drives. Presses and the clock
// reaching a gate or the end move the run; the run starts, stops, and limits
// the clock. Listeners hear about run state changes only, never frames.
export class TimelineTransport {
  private run: RunState = initialRun
  private readonly listeners = new Set<() => void>()

  // model is the Timeline the run plays; clock is the playhead it moves.
  constructor(
    private model: TimelineModel,
    readonly clock: PlayheadClock = new PlayheadClock(),
  ) {}

  // subscribe calls onChange after the run state changes and returns the
  // unsubscribe function.
  readonly subscribe = (onChange: () => void) => {
    this.listeners.add(onChange)
    return () => {
      this.listeners.delete(onChange)
    }
  }

  // getRun returns the current run state, for useSyncExternalStore.
  readonly getRun = () => this.run

  // getModel returns the Timeline the run plays.
  getModel(): TimelineModel {
    return this.model
  }

  // setModel replaces the Timeline after an edit, keeping the run and moving
  // the clock's next stop to the edited gates.
  setModel(model: TimelineModel) {
    if (model === this.model) return
    this.model = model
    this.syncClock()
  }

  // press applies a transport button press. It returns whether the run moved.
  press(press: TransportPress): boolean {
    const event = pressEvent(this.run, press, this.clock.time())
    return event ? this.dispatch(event) : false
  }

  // dispatch applies one TimelineRun.tla action. A refused action changes
  // nothing and returns false.
  dispatch(event: RunEvent): boolean {
    // Apply the action, ignoring one whose guard does not hold.
    const next = reduceRun(this.run, event)
    if (next === this.run) return false
    this.run = next

    // A run starts from timeline zero and returns there when it stops, as the
    // timeline-runner resets its playhead.
    if (
      event.type === 'StartSimulate' ||
      event.type === 'ArmTimeline' ||
      next.phase === 'stopped'
    ) {
      this.clock.seek(0)
    }

    // Start, stop, and limit the clock for the new state, then tell React.
    this.syncClock()
    for (const listener of this.listeners) listener()
    return true
  }

  // seek scrubs the playhead while stopped or simulating. A live run is never
  // scrubbed.
  seek(atNs: number): boolean {
    if (this.run.phase !== 'stopped' && this.run.phase !== 'simulate') {
      return false
    }
    this.clock.seek(Math.min(atNs, this.model.durationNs))
    this.syncClock()
    return true
  }

  // dispose stops the clock and drops every listener.
  dispose() {
    this.clock.dispose()
    this.listeners.clear()
  }

  // syncClock runs the clock while the run state advances it, limited to the
  // next unreleased gate or the end, and pauses it otherwise.
  private syncClock() {
    // Pause the clock in every state that holds the playhead still.
    if (!isClockRunning(this.run)) {
      this.clock.setLimit(Infinity, null)
      this.clock.pause()
      return
    }

    // Stop at the next gate or the end, then report reaching it.
    const stop = nextStop(this.model, this.run.released, this.clock.time())
    this.clock.setLimit(stop.atNs, () => {
      if (stop.gate) {
        this.dispatch({ type: 'HitGate', gate: stop.gate })
        return
      }
      const phase = this.run.phase
      this.dispatch(
        phase === 'simulate' ? { type: 'StopSimulate' } : { type: 'FinishRun' },
      )
    })
    this.clock.play()
  }
}
