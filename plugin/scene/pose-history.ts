import {
  type Chunk,
  ChunkEncoding,
} from '@s4wave/core/timeseries/timeseries.pb.js'
import type { WatchSegmentsResponse } from '@s4wave/sdk/timeseries/timeseries.pb.js'
import type { Transform } from '@s4wave/sdk/scene/scene.pb.js'

// FRAME_LABEL and COMPONENT_LABEL are the labels the pose recorder gives
// each series: the frame it moves and which of the frame's seven transform
// components it holds, positions first.
export const FRAME_LABEL = 'frame'
export const COMPONENT_LABEL = 'component'
const components = ['x', 'y', 'z', 'qx', 'qy', 'qz', 'qw'] as const

// Knots are one series' fitted knots in time order: a reader interpolates
// linearly between valued knots, and a NaN knot starts a gap that lasts to
// the next valued knot.
interface Knots {
  times: number[]
  values: number[]
}

// decodeFitted reads a fitted chunk's knots: a little-endian float64
// quantum, then per knot a uvarint time delta from the previous knot (or the
// chunk's min time) and a uvarint word whose low bit marks a gap and whose
// other bits are the zigzag delta in quanta from the previous valued knot.
// Values up to 2^53 quanta read exactly, far past any pose's range.
export function decodeFitted(chunk: Chunk, out: Knots, after: number): void {
  const data = chunk.data ?? new Uint8Array()
  if (data.length < 8) throw new Error('fitted chunk shorter than its header')
  const view = new DataView(data.buffer, data.byteOffset, data.byteLength)
  const quantum = view.getFloat64(0, true)
  if (!(quantum > 0)) throw new Error(`fitted chunk quantum ${quantum}`)
  let pos = 8
  const uvarint = () => {
    let v = 0
    let scale = 1
    for (;;) {
      if (pos >= data.length) throw new Error('fitted chunk cut short')
      const b = data[pos++]
      v += (b & 0x7f) * scale
      if (b < 0x80) return v
      scale *= 128
    }
  }
  let t = Number(chunk.minTime ?? 0n)
  let q = 0
  while (pos < data.length) {
    t += uvarint()
    const word = uvarint()
    let v = NaN
    if (word % 2 === 0) {
      const z = word / 2
      q += z % 2 === 0 ? z / 2 : -(z + 1) / 2
      v = q * quantum
    }
    if (t > after) {
      out.times.push(t)
      out.values.push(v)
    }
  }
}

// RecordedFrame is one frame's seven series.
interface RecordedFrame {
  series: Knots[]
}

// Span is a stretch of time, in Unix milliseconds, that stored history
// covers.
export interface Span {
  from: number
  to: number
}

// PoseHistory holds the stored poses one recorder's watch has sent, by
// frame, for the last HISTORY_MS before through: the window the time bar can
// seek in. It reads a frame's pose at any time by linear interpolation between
// knots, as the fitted encoding stores them.
export class PoseHistory {
  private readonly frames = new Map<string, RecordedFrame>()
  // series maps each named series to its frame and component. The watch names
  // a series only in the first response that carries it, so the mapping
  // outlives its frame's pruning: a frame that returns to the scene reuses it.
  private readonly series = new Map<
    bigint,
    { key: string; component: number }
  >()
  // through is the latest time the stored history covers.
  through = 0

  // apply adds one watch response: the series it names and each segment's
  // knots later than their series' latest. It then drops what fell out of
  // the window.
  apply(resp: WatchSegmentsResponse): void {
    for (const named of resp.series ?? []) {
      const get = (name: string) =>
        named.labels?.labels?.find((l) => l.name === name)?.value ?? ''
      const component = components.indexOf(
        get(COMPONENT_LABEL) as (typeof components)[number],
      )
      const key = get(FRAME_LABEL)
      if (!key || component < 0) continue
      this.series.set(named.series ?? 0n, { key, component })
    }
    for (const seg of resp.segments ?? []) {
      for (const sc of seg.series ?? []) {
        const s = this.series.get(sc.series ?? 0n)
        if (!s) continue
        let frame = this.frames.get(s.key)
        if (!frame) {
          frame = {
            series: components.map(() => ({ times: [], values: [] })),
          }
          this.frames.set(s.key, frame)
        }
        const knots = frame.series[s.component]
        for (const chunk of sc.chunks ?? []) {
          if (chunk.encoding !== ChunkEncoding.FITTED) continue
          decodeFitted(chunk, knots, knots.times.at(-1) ?? -Infinity)
        }
      }
    }
    this.through = Math.max(this.through, Number(resp.through ?? 0n))
    this.prune(this.through - HISTORY_MS)
  }

  // prune drops the knots before cutoff, keeping the last one at or before it
  // so a read at cutoff still interpolates, and drops a frame once no series
  // holds a pose at or after cutoff: every series is empty or ends in a gap
  // that began at or before cutoff. A frame that stands still keeps its last
  // valued knot, since it still holds that pose.
  private prune(cutoff: number) {
    for (const [key, frame] of this.frames) {
      let live = false
      for (const knots of frame.series) {
        const drop = before(knots.times, cutoff) - 1
        if (drop > 0) {
          knots.times.splice(0, drop)
          knots.values.splice(0, drop)
        }
        const last = knots.times.length - 1
        if (
          last > 0 ||
          (last === 0 &&
            (knots.times[0] > cutoff || !Number.isNaN(knots.values[0])))
        ) {
          live = true
        }
      }
      if (!live) this.frames.delete(key)
    }
  }

  // at is the frame's stored pose at t, or undefined when no stored history
  // covers t: before its first knot, inside a gap, or after the history's
  // end. Between the last valued knot and a gap knot the frame holds its
  // last pose, as the recorder saw it hold.
  at(frameKey: string, t: number): Transform | undefined {
    const frame = this.frames.get(frameKey)
    if (!frame || t > this.through) return undefined
    const v: number[] = []
    for (const knots of frame.series) {
      const x = sample(knots, t)
      if (Number.isNaN(x)) return undefined
      v.push(x)
    }
    const n = Math.hypot(v[3], v[4], v[5], v[6]) || 1
    return {
      position: { x: v[0], y: v[1], z: v[2] },
      orientation: { x: v[3] / n, y: v[4] / n, z: v[5] / n, w: v[6] / n },
      scale: 1,
    }
  }

  // spans appends the stretches of time the stored history covers for each
  // frame, from the x series' valued runs.
  spans(all: Span[]): void {
    for (const frame of this.frames.values()) {
      const { times, values } = frame.series[0]
      let from: number | undefined
      for (let i = 0; i < times.length; i++) {
        if (Number.isNaN(values[i])) {
          if (from !== undefined) all.push({ from, to: times[i] })
          from = undefined
        } else if (from === undefined) from = times[i]
      }
      if (from !== undefined) all.push({ from, to: this.through })
    }
  }
}

// HISTORY_MS is how far back the time bar reads stored history.
export const HISTORY_MS = 60 * 60 * 1000

// RecorderState is one recorder watch: loading before its first response,
// ready after it, or failed with the watch's reason.
export type RecorderState =
  | { kind: 'loading' }
  | { kind: 'ready'; history: PoseHistory }
  | { kind: 'failed'; message: string }

// SceneHistory holds the stored history of a Scene's recorded tracks outside
// React, one PoseHistory per recorder, since series numbers are local to a
// recorder's store. The canvas samples it at the clock's time each frame.
export class SceneHistory {
  private readonly recorders = new Map<string, RecorderState>()
  private readonly listeners = new Set<() => void>()
  private version = 0

  // subscribe calls onChange after a recorder's state or history changes.
  readonly subscribe = (onChange: () => void) => {
    this.listeners.add(onChange)
    return () => {
      this.listeners.delete(onChange)
    }
  }

  // getVersion counts changes, for useSyncExternalStore.
  readonly getVersion = () => this.version

  // open starts a recorder's watch as loading.
  open(recorder: string) {
    this.recorders.set(recorder, { kind: 'loading' })
    this.changed()
  }

  // apply adds one watch response to a recorder's history.
  apply(recorder: string, resp: WatchSegmentsResponse) {
    const state = this.recorders.get(recorder)
    let history: PoseHistory
    if (state?.kind === 'ready') history = state.history
    else {
      history = new PoseHistory()
      this.recorders.set(recorder, { kind: 'ready', history })
    }
    history.apply(resp)
    this.changed()
  }

  // fail ends a recorder's watch with its reason.
  fail(recorder: string, message: string) {
    this.recorders.set(recorder, { kind: 'failed', message })
    this.changed()
  }

  // clear forgets every recorder, when the watches stop.
  clear() {
    if (this.recorders.size === 0) return
    this.recorders.clear()
    this.changed()
  }

  // state is the recorders' combined state: idle with none, failed if any
  // failed, loading if any has not answered, else ready.
  state(): 'idle' | 'loading' | 'ready' | { failed: string } {
    if (this.recorders.size === 0) return 'idle'
    let loading = false
    for (const state of this.recorders.values()) {
      if (state.kind === 'failed') return { failed: state.message }
      if (state.kind === 'loading') loading = true
    }
    return loading ? 'loading' : 'ready'
  }

  // at is a frame's stored pose at t from the recorder that stores its
  // track, or undefined when no stored history covers t.
  at(
    recorder: string | undefined,
    frameKey: string,
    t: number,
  ): Transform | undefined {
    const state = recorder ? this.recorders.get(recorder) : undefined
    return state?.kind === 'ready' ? state.history.at(frameKey, t) : undefined
  }

  // through is the latest time any recorder's history covers, or 0.
  through(): number {
    let through = 0
    for (const state of this.recorders.values()) {
      if (state.kind === 'ready') {
        through = Math.max(through, state.history.through)
      }
    }
    return through
  }

  // spans are the stretches of time any recorded frame's history covers,
  // merged, in time order.
  spans(): Span[] {
    const all: Span[] = []
    for (const state of this.recorders.values()) {
      if (state.kind === 'ready') state.history.spans(all)
    }
    all.sort((a, b) => a.from - b.from)
    const merged: Span[] = []
    for (const s of all) {
      const last = merged.at(-1)
      if (last && s.from <= last.to) last.to = Math.max(last.to, s.to)
      else merged.push({ ...s })
    }
    return merged
  }

  // changed tells subscribers the history changed.
  private changed() {
    this.version++
    for (const listener of this.listeners) listener()
  }
}

// before counts the knots at or before t.
function before(times: number[], t: number): number {
  let lo = 0
  let hi = times.length
  while (lo < hi) {
    const mid = (lo + hi) >> 1
    if (times[mid] <= t) lo = mid + 1
    else hi = mid
  }
  return lo
}

// sample reads a series at t: NaN before its first knot or inside a gap,
// the interpolation between the valued knots around t, or the last valued
// knot's value when the next knot is a gap or there is none yet.
function sample({ times, values }: Knots, t: number): number {
  const i = before(times, t) - 1
  if (i < 0) return NaN
  const a = values[i]
  const b = values[i + 1]
  if (Number.isNaN(a) || b === undefined || Number.isNaN(b)) return a
  const ta = times[i]
  return a + ((b - a) * (t - ta)) / (times[i + 1] - ta)
}
