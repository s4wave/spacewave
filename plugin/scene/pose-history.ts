import {
  type Chunk,
  ChunkEncoding,
} from '@s4wave/core/timeseries/timeseries.pb.js'
import type { PoseEstimateInput } from '@s4wave/sdk/scene/posetrack/posetrack.pb.js'
import type { Transform } from '@s4wave/sdk/scene/scene.pb.js'
import type { WatchSegmentsResponse } from '@s4wave/sdk/timeseries/timeseries.pb.js'

// Series label names written by core/poserecorder.
export const FRAME_LABEL = 'frame'
export const COMPONENT_LABEL = 'component'
export const SOURCE_LABEL = 'source'
export const KIND_LABEL = 'kind'
export const KIND_ESTIMATE = 'estimate'
export const CALIBRATION_REV_LABEL = 'calibration_rev'
export const RULE_LABEL = 'rule'
export const INPUTS_LABEL = 'inputs'
export const FLOWGRAPH_LABEL = 'flowgraph'
export const NODE_LABEL = 'node'
export const CONFIDENCE_COMPONENT = 'confidence'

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
  // Read the float64 quantum from the chunk header.
  const data = chunk.data ?? new Uint8Array()
  if (data.length < 8) throw new Error('fitted chunk shorter than its header')
  const view = new DataView(data.buffer, data.byteOffset, data.byteLength)
  const quantum = view.getFloat64(0, true)
  if (!(quantum > 0)) throw new Error(`fitted chunk quantum ${quantum}`)

  // Decode each knot's uvarint time delta and value word.
  let pos = 8
  const uvarint = () => {
    let v = 0
    let scale = 1
    for (;;) {
      if (pos >= data.length) throw new Error('fitted chunk cut short')
      const b = data[pos++]!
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

// RecordedStream holds one (frame, source, kind, metadata) variant's seven
// transform series plus its optional confidence series.
interface RecordedStream {
  frameKey: string
  source: string
  kind: string
  calibrationRev: string
  rule: string
  inputs: string
  flowgraphKey: string
  nodeId: string
  series: Knots[]
  confidence?: Knots
}

// SeriesRef identifies the stream variant and component slot a series number
// writes to.
interface SeriesRef {
  variantKey: string
  frameKey: string
  source: string
  kind: string
  calibrationRev: string
  rule: string
  inputs: string
  flowgraphKey: string
  nodeId: string
  component: number
  isConfidence: boolean
}

// Span is a stretch of time, in Unix milliseconds, that stored history
// covers.
export interface Span {
  from: number
  to: number
}

// HistoricalObservation is one source's observation reconstructed from stored
// history at a pinned time.
export interface HistoricalObservation {
  frameKey: string
  source: string
  transform: Transform
  observedAt: number
  ageMs: number
  confidence?: number
  calibrationRev: string
  gapped: boolean
}

// HistoricalEstimate is one separate estimate reconstructed from stored
// history at a pinned time, preserving its linked inputs.
export interface HistoricalEstimate {
  frameKey: string
  source: string
  transform: Transform
  observedAt: number
  ageMs: number
  confidence?: number
  rule: string
  inputs: PoseEstimateInput[]
  flowgraphKey: string
  nodeId: string
  gapped: boolean
}

// PoseHistory holds the stored observations and separate estimates one
// recorder's watch has sent for the last HISTORY_MS before through: the window
// the time bar can seek in. It reads a pose at any time by linear
// interpolation between knots, as the fitted encoding stores them.
export class PoseHistory {
  private readonly streams = new Map<string, RecordedStream>()
  // series maps each named series number to its stream variant and component.
  // The watch names a series only in the first response that carries it, so
  // the mapping outlives pruning: a stream that returns reuses it.
  private readonly series = new Map<bigint, SeriesRef>()
  // through is the latest time the stored history covers.
  through = 0

  // apply adds one watch response: the series it names and each segment's
  // knots later than their series' latest. It then drops what fell out of
  // the window.
  apply(resp: WatchSegmentsResponse): void {
    // Index newly named series by their full label metadata.
    for (const named of resp.series ?? []) {
      const get = (name: string) =>
        named.labels?.labels?.find((l) => l.name === name)?.value ?? ''
      const frameKey = get(FRAME_LABEL)
      const compName = get(COMPONENT_LABEL)
      const isConfidence = compName === CONFIDENCE_COMPONENT
      const component = isConfidence
        ? -1
        : components.indexOf(compName as (typeof components)[number])
      if (!frameKey || (!isConfidence && component < 0)) continue
      const source = get(SOURCE_LABEL)
      const kind = get(KIND_LABEL)
      const calibrationRev = get(CALIBRATION_REV_LABEL)
      const rule = get(RULE_LABEL)
      const inputs = get(INPUTS_LABEL)
      const flowgraphKey = get(FLOWGRAPH_LABEL)
      const nodeId = get(NODE_LABEL)
      const variantKey = [
        frameKey,
        source,
        kind,
        calibrationRev,
        rule,
        inputs,
        flowgraphKey,
        nodeId,
      ].join('\0')
      this.series.set(named.series ?? 0n, {
        variantKey,
        frameKey,
        source,
        kind,
        calibrationRev,
        rule,
        inputs,
        flowgraphKey,
        nodeId,
        component,
        isConfidence,
      })
    }

    // Decode incoming fitted chunks into each stream's knots.
    for (const seg of resp.segments ?? []) {
      for (const sc of seg.series ?? []) {
        const ref = this.series.get(sc.series ?? 0n)
        if (!ref) continue
        let stream = this.streams.get(ref.variantKey)
        if (!stream) {
          stream = {
            frameKey: ref.frameKey,
            source: ref.source,
            kind: ref.kind,
            calibrationRev: ref.calibrationRev,
            rule: ref.rule,
            inputs: ref.inputs,
            flowgraphKey: ref.flowgraphKey,
            nodeId: ref.nodeId,
            series: components.map(() => ({ times: [], values: [] })),
          }
          this.streams.set(ref.variantKey, stream)
        }
        const knots = ref.isConfidence
          ? (stream.confidence ??= { times: [], values: [] })
          : stream.series[ref.component]!
        for (const chunk of sc.chunks ?? []) {
          if (chunk.encoding !== ChunkEncoding.FITTED) continue
          decodeFitted(chunk, knots, knots.times.at(-1) ?? -Infinity)
        }
      }
    }

    // Advance the history end and prune knots older than the seekable window.
    this.through = Math.max(this.through, Number(resp.through ?? 0n))
    this.prune(this.through - HISTORY_MS)
  }

  // prune drops the knots before cutoff, keeping the last one at or before it
  // so a read at cutoff still interpolates, and drops a stream once no series
  // holds a pose at or after cutoff: every series is empty or ends in a gap
  // that began at or before cutoff.
  private prune(cutoff: number) {
    for (const [key, stream] of this.streams) {
      let live = false
      const allSeries = stream.confidence
        ? [...stream.series, stream.confidence]
        : stream.series
      for (const knots of allSeries) {
        const drop = before(knots.times, cutoff) - 1
        if (drop > 0) {
          knots.times.splice(0, drop)
          knots.values.splice(0, drop)
        }
        const last = knots.times.length - 1
        if (
          last > 0 ||
          (last === 0 &&
            (knots.times[0]! > cutoff || !Number.isNaN(knots.values[0]!)))
        ) {
          live = true
        }
      }
      if (!live) this.streams.delete(key)
    }
  }

  // at is the frame's primary stored observation at t, or undefined when no
  // active stored history covers t (before its first knot, inside a gap, or
  // after the history's end).
  at(frameKey: string, t: number): Transform | undefined {
    // Reject reads past the end of stored history.
    if (t > this.through) return undefined

    // Prefer an unnamed legacy observation, otherwise pick the newest active
    // raw observation at t.
    let best: HistoricalObservation | undefined
    for (const obs of this.observationsAt(frameKey, t)) {
      if (obs.gapped) continue
      if (obs.source === '') return obs.transform
      if (
        !best ||
        obs.observedAt > best.observedAt ||
        (obs.observedAt === best.observedAt && obs.source < best.source)
      ) {
        best = obs
      }
    }
    return best?.transform
  }

  // observationsAt reconstructs every raw observation source for frameKey at
  // pinned time t, keeping the last reliable reading prior to a gap with
  // gapped=true so comparisons show true age without inventing a current pose.
  observationsAt(frameKey: string, t: number): HistoricalObservation[] {
    // Evaluate every raw observation variant for frameKey and deduplicate by
    // source, keeping the variant with the newest observation at or before t.
    const bySource = new Map<string, HistoricalObservation>()
    for (const stream of this.streams.values()) {
      if (stream.frameKey !== frameKey || stream.kind === KIND_ESTIMATE) {
        continue
      }
      const evaluated = evaluateStreamAt(stream, t)
      if (!evaluated) continue
      const obs: HistoricalObservation = {
        frameKey,
        source: stream.source,
        transform: evaluated.transform,
        observedAt: evaluated.observedAt,
        ageMs: t - evaluated.observedAt,
        confidence: evaluated.confidence,
        calibrationRev: stream.calibrationRev,
        gapped: evaluated.gapped,
      }
      const prev = bySource.get(stream.source)
      if (
        !prev ||
        obs.observedAt > prev.observedAt ||
        (obs.observedAt === prev.observedAt && prev.gapped && !obs.gapped)
      ) {
        bySource.set(stream.source, obs)
      }
    }

    // Return observations in deterministic source order.
    return [...bySource.values()].sort((a, b) =>
      a.source.localeCompare(b.source),
    )
  }

  // estimatesAt reconstructs every separate estimate for frameKey at pinned
  // time t, resolving each linked input's capturedAt and calibrationRev from
  // the raw observations at t when available.
  estimatesAt(frameKey: string, t: number): HistoricalEstimate[] {
    // Index raw observations at t so estimate inputs resolve their calibration
    // and capture timestamps.
    const obsBySource = new Map<string, HistoricalObservation>()
    for (const obs of this.observationsAt(frameKey, t)) {
      obsBySource.set(obs.source, obs)
    }

    // Evaluate every estimate variant for frameKey and deduplicate by source.
    const bySource = new Map<string, HistoricalEstimate>()
    for (const stream of this.streams.values()) {
      if (stream.frameKey !== frameKey || stream.kind !== KIND_ESTIMATE) {
        continue
      }
      const evaluated = evaluateStreamAt(stream, t)
      if (!evaluated) continue
      const inputs = decodeEstimateInputs(frameKey, stream.inputs).map(
        (input) => {
          const srcObs =
            !input.frameKey || input.frameKey === frameKey
              ? obsBySource.get(input.source ?? '')
              : undefined
          return srcObs
            ? {
                ...input,
                capturedAt: new Date(srcObs.observedAt),
                calibrationRev: srcObs.calibrationRev,
              }
            : input
        },
      )
      const est: HistoricalEstimate = {
        frameKey,
        source: stream.source,
        transform: evaluated.transform,
        observedAt: evaluated.observedAt,
        ageMs: t - evaluated.observedAt,
        confidence: evaluated.confidence,
        rule: stream.rule,
        inputs,
        flowgraphKey: stream.flowgraphKey,
        nodeId: stream.nodeId,
        gapped: evaluated.gapped,
      }
      const prev = bySource.get(stream.source)
      if (
        !prev ||
        est.observedAt > prev.observedAt ||
        (est.observedAt === prev.observedAt && prev.gapped && !est.gapped)
      ) {
        bySource.set(stream.source, est)
      }
    }

    // Return estimates in deterministic source order.
    return [...bySource.values()].sort((a, b) =>
      a.source.localeCompare(b.source),
    )
  }

  // spans appends the stretches of time the stored history covers for each
  // stream, from the x series' valued runs.
  spans(all: Span[]): void {
    for (const stream of this.streams.values()) {
      const { times, values } = stream.series[0]!
      let from: number | undefined
      for (let i = 0; i < times.length; i++) {
        if (Number.isNaN(values[i]!)) {
          if (from !== undefined) all.push({ from, to: times[i]! })
          from = undefined
        } else if (from === undefined) from = times[i]!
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

  // observationsAt aggregates all raw observations for frameKey at pinned time
  // t across every ready recorder, ordered by source.
  observationsAt(frameKey: string, t: number): HistoricalObservation[] {
    // Merge per-source observations across recorders, keeping newest capture.
    const merged = new Map<string, HistoricalObservation>()
    for (const state of this.recorders.values()) {
      if (state.kind !== 'ready') continue
      for (const obs of state.history.observationsAt(frameKey, t)) {
        const prev = merged.get(obs.source)
        if (
          !prev ||
          obs.observedAt > prev.observedAt ||
          (obs.observedAt === prev.observedAt && prev.gapped && !obs.gapped)
        ) {
          merged.set(obs.source, obs)
        }
      }
    }
    return [...merged.values()].sort((a, b) => a.source.localeCompare(b.source))
  }

  // estimatesAt aggregates all separate estimates for frameKey at pinned time
  // t across every ready recorder, ordered by source.
  estimatesAt(frameKey: string, t: number): HistoricalEstimate[] {
    // Index merged observations so cross-recorder estimate inputs resolve too.
    const obsBySource = new Map<string, HistoricalObservation>()
    for (const obs of this.observationsAt(frameKey, t)) {
      obsBySource.set(obs.source, obs)
    }

    // Merge per-source estimates across recorders, enriching linked inputs.
    const merged = new Map<string, HistoricalEstimate>()
    for (const state of this.recorders.values()) {
      if (state.kind !== 'ready') continue
      for (const est of state.history.estimatesAt(frameKey, t)) {
        const enriched: HistoricalEstimate = {
          ...est,
          inputs: est.inputs.map((input) => {
            const srcObs =
              !input.frameKey || input.frameKey === frameKey
                ? obsBySource.get(input.source ?? '')
                : undefined
            return srcObs
              ? {
                  ...input,
                  capturedAt: new Date(srcObs.observedAt),
                  calibrationRev: srcObs.calibrationRev,
                }
              : input
          }),
        }
        const prev = merged.get(enriched.source)
        if (
          !prev ||
          enriched.observedAt > prev.observedAt ||
          (enriched.observedAt === prev.observedAt &&
            prev.gapped &&
            !enriched.gapped)
        ) {
          merged.set(enriched.source, enriched)
        }
      }
    }
    return [...merged.values()].sort((a, b) => a.source.localeCompare(b.source))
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
    if (times[mid]! <= t) lo = mid + 1
    else hi = mid
  }
  return lo
}

// evaluateKnotsAt evaluates one series at t, returning the interpolated or
// held value when active, or the last valued knot before a gap with
// gapped=true. Returns undefined when no valued knot exists at or before t.
function evaluateKnotsAt(
  { times, values }: Knots,
  t: number,
): { value: number; observedAt: number; gapped: boolean } | undefined {
  // Locate the latest knot at or before t.
  const idx = before(times, t) - 1
  if (idx < 0) return undefined

  // Walk back to the latest valued knot at or before t to detect gaps.
  let lastValIdx = idx
  let gapped = false
  while (lastValIdx >= 0 && Number.isNaN(values[lastValIdx]!)) {
    gapped = true
    lastValIdx--
  }
  if (lastValIdx < 0) return undefined

  // Interpolate linearly when t lies between two valued knots without a gap;
  // the continuous stream covers t so observedAt is t. Otherwise hold at ta.
  const a = values[lastValIdx]!
  const ta = times[lastValIdx]!
  const b = values[lastValIdx + 1]
  const tb = times[lastValIdx + 1]
  let value = a
  let observedAt = ta
  if (!gapped && b !== undefined && tb !== undefined && !Number.isNaN(b)) {
    value = a + ((b - a) * (t - ta)) / (tb - ta)
    observedAt = t
  }
  return { value, observedAt, gapped }
}

// evaluateStreamAt reconstructs one stream's transform, optional confidence,
// observed timestamp and gap state at t.
function evaluateStreamAt(
  stream: RecordedStream,
  t: number,
):
  | {
      transform: Transform
      observedAt: number
      confidence?: number
      gapped: boolean
    }
  | undefined {
  // Evaluate all seven transform components.
  const vals: number[] = []
  let observedAt = -Infinity
  let gapped = false
  for (const knots of stream.series) {
    const res = evaluateKnotsAt(knots, t)
    if (!res) return undefined
    vals.push(res.value)
    observedAt = Math.max(observedAt, res.observedAt)
    gapped = gapped || res.gapped
  }

  // Evaluate optional confidence, preserving last-known confidence when a
  // stream-wide outage gap followed the same reading.
  let confidence: number | undefined
  if (stream.confidence) {
    const c = evaluateKnotsAt(stream.confidence, t)
    if (c && (!c.gapped || (gapped && c.observedAt === observedAt))) {
      confidence = c.value
    }
  }

  // Normalize the quaternion and assemble the Transform.
  const n = Math.hypot(vals[3]!, vals[4]!, vals[5]!, vals[6]!) || 1
  return {
    transform: {
      position: { x: vals[0]!, y: vals[1]!, z: vals[2]! },
      orientation: {
        x: vals[3]! / n,
        y: vals[4]! / n,
        z: vals[5]! / n,
        w: vals[6]! / n,
      },
      scale: 1,
    },
    observedAt,
    confidence,
    gapped,
  }
}

// decodeEstimateInputs parses the comma-separated InputsLabel format written
// by core/poserecorder.
function decodeEstimateInputs(
  estimateFrame: string,
  encoded: string,
): PoseEstimateInput[] {
  // Return empty when no inputs label is present.
  if (!encoded) return []

  // Split and unescape each frame/source entry.
  const unescape = (s: string) =>
    s.replaceAll('%40', '@').replaceAll('%2C', ',').replaceAll('%25', '%')
  return encoded.split(',').map((part) => {
    const at = part.indexOf('@')
    if (at >= 0) {
      return {
        frameKey: unescape(part.slice(0, at)),
        source: unescape(part.slice(at + 1)),
      }
    }
    return { frameKey: estimateFrame, source: unescape(part) }
  })
}
