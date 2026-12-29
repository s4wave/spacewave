import type { Input } from '@s4wave/media/frametrack/frametrack.pb.js'

/**
 * maxPendingInputs bounds keyboard and button transitions waiting to be sent.
 */
const maxPendingInputs = 32

/**
 * PendingInput records which pointer moves can be replaced without losing a
 * button transition.
 */
interface PendingInput {
  input: Input
  motionButtons?: number
}

/**
 * maxScrollDelta bounds coalesced scroll deltas to match frametrack validation.
 */
const maxScrollDelta = 10000

/**
 * clampScroll clamps a summed scroll delta into [-maxScrollDelta, maxScrollDelta].
 */
function clampScroll(delta: number): number {
  return Math.max(-maxScrollDelta, Math.min(maxScrollDelta, delta))
}

/** FrameInput is the input stream for one connection attempt. */
export class FrameInput implements AsyncIterable<Input> {
  private readonly pending: PendingInput[] = []
  private wake: (() => void) | undefined
  private ended: { detail?: Error } | undefined

  /** push preserves key and button order and coalesces successive motion and scroll. */
  public push(input: Input, motionButtons?: number): void {
    // Only motion with the same button state can replace an earlier position.
    if (this.ended) return
    const last = this.pending.at(-1)
    if (
      last &&
      motionButtons !== undefined &&
      last.motionButtons === motionButtons
    ) {
      last.input = input
      return
    }

    // Coalesce consecutive scroll events by summing their deltas so smooth
    // trackpad gestures never overflow maxPendingInputs.
    if (
      last?.input.event?.case === 'scroll' &&
      input.event?.case === 'scroll'
    ) {
      const prev = last.input.event.value
      const next = input.event.value
      last.input = {
        event: {
          case: 'scroll',
          value: {
            deltaX: clampScroll((prev.deltaX ?? 0) + (next.deltaX ?? 0)),
            deltaY: clampScroll((prev.deltaY ?? 0) + (next.deltaY ?? 0)),
          },
        },
      }
      return
    }

    // End a blocked controller before dropping a key or button transition.
    if (this.pending.length === maxPendingInputs) {
      this.close(new Error('The Device stopped accepting input.'))
      return
    }
    this.pending.push({ input, motionButtons })
    this.wake?.()
  }

  /** pushControl coalesces non-interactive feedback (ack or resize) without filling the key/button queue. */
  public pushControl(input: Input): void {
    if (this.ended) return
    const eventCase = input.event?.case
    if (eventCase === 'ack' || eventCase === 'resize') {
      const idx = this.pending.findIndex(
        (p) => p.input.event?.case === eventCase,
      )
      if (idx !== -1) {
        this.pending[idx] = { input }
        this.wake?.()
        return
      }
      if (this.pending.length >= maxPendingInputs) {
        return
      }
      this.pending.push({ input })
      this.wake?.()
      return
    }
    this.push(input)
  }

  /** close releases pending reads and drops input for the old connection. */
  public close(detail?: Error): void {
    this.ended ??= { detail }
    this.pending.length = 0
    this.wake?.()
  }

  /** [Symbol.asyncIterator] waits for input or for the connection to close. */
  public async *[Symbol.asyncIterator](): AsyncIterator<Input> {
    while (!this.ended) {
      const next = this.pending.shift()
      if (next) {
        yield next.input
        continue
      }
      await new Promise<void>((resolve) => {
        this.wake = resolve
      })
      this.wake = undefined
    }
    if (this.ended.detail) throw this.ended.detail
  }
}
