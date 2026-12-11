import type { FrameScheduler } from './playhead-clock.js'

// FakeFrames stands in for the browser's display frames in tests: time moves
// only when advance runs the frames requested so far.
export class FakeFrames implements FrameScheduler {
  private at = 0
  private nextId = 1
  private readonly pending = new Map<number, () => void>()

  // request queues callback for the next advance.
  request(callback: () => void): number {
    const id = this.nextId++
    this.pending.set(id, callback)
    return id
  }

  // cancel drops a queued frame.
  cancel(id: number): void {
    this.pending.delete(id)
  }

  // now returns the fake time in milliseconds.
  now(): number {
    return this.at
  }

  // waiting reports how many frames are queued.
  waiting(): number {
    return this.pending.size
  }

  // advance moves time by ms and runs one display frame.
  advance(ms: number): void {
    this.at += ms
    const callbacks = [...this.pending.values()]
    this.pending.clear()
    for (const callback of callbacks) callback()
  }
}
