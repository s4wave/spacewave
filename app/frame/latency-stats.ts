/** LatencySummary summarizes percentiles (in milliseconds) over recorded samples. */
export interface LatencySummary {
  count: number
  p50: number
  p95: number
  p99: number
  max: number
}

/** FrameLatencySnapshot reports per-stage viewer latency metrics over the ring. */
export interface FrameLatencySnapshot {
  frames: number
  keyframes: number
  deltas: number
  stallsOver50ms: number
  ipcMs: LatencySummary
  encodeMs: LatencySummary
  decodeMs: LatencySummary
  keyframeDecodeMs: LatencySummary
  deltaDecodeMs: LatencySummary
  presentMs: LatencySummary
  viewerTotalMs: LatencySummary
  interFrameMs: LatencySummary
}

/** FrameLatencyDebugHandle is exposed on globalThis for scripted latency probes. */
export interface FrameLatencyDebugHandle {
  snapshot: () => FrameLatencySnapshot
  reset: () => void
}

declare global {
  var __spacewaveFrameLatency: FrameLatencyDebugHandle | undefined
}

const defaultCapacity = 512

/** summarize computes p50/p95/p99/max over valid non-negative samples in values. */
function summarize(values: Float64Array, len: number): LatencySummary {
  const valid: number[] = []
  for (let i = 0; i < len; i++) {
    const v = values[i]!
    if (Number.isFinite(v) && v >= 0) {
      valid.push(v)
    }
  }
  const count = valid.length
  if (count === 0) {
    return { count: 0, p50: 0, p95: 0, p99: 0, max: 0 }
  }
  valid.sort((a, b) => a - b)
  const at = (q: number) =>
    valid[Math.min(count - 1, Math.floor(q * (count - 1)))]!
  return {
    count,
    p50: Math.round(at(0.5) * 100) / 100,
    p95: Math.round(at(0.95) * 100) / 100,
    p99: Math.round(at(0.99) * 100) / 100,
    max: Math.round(valid[count - 1]! * 100) / 100,
  }
}

/**
 * FrameLatencyRing records per-frame viewer stage timings into pre-allocated
 * Float64Array rings with zero per-frame heap allocations.
 */
export class FrameLatencyRing {
  private readonly capacity: number
  private readonly ipcMs: Float64Array
  private readonly encodeMs: Float64Array
  private readonly decodeMs: Float64Array
  private readonly presentMs: Float64Array
  private readonly viewerTotalMs: Float64Array
  private readonly interFrameMs: Float64Array
  private readonly keyframeFlags: Uint8Array
  private writeIndex = 0
  private filled = 0
  private lastPresentedMs = -1

  constructor(capacity = defaultCapacity) {
    this.capacity = Math.max(16, capacity)
    this.ipcMs = new Float64Array(this.capacity)
    this.encodeMs = new Float64Array(this.capacity)
    this.decodeMs = new Float64Array(this.capacity)
    this.presentMs = new Float64Array(this.capacity)
    this.viewerTotalMs = new Float64Array(this.capacity)
    this.interFrameMs = new Float64Array(this.capacity)
    this.keyframeFlags = new Uint8Array(this.capacity)
  }

  /** record stores one presented frame's timings without allocating. */
  public record(
    ipcMs: number,
    encodeMs: number,
    decodeMs: number,
    presentMs: number,
    viewerTotalMs: number,
    presentedMs: number,
    keyframe: boolean,
  ): void {
    const idx = this.writeIndex
    this.ipcMs[idx] = ipcMs
    this.encodeMs[idx] = encodeMs
    this.decodeMs[idx] = decodeMs
    this.presentMs[idx] = presentMs
    this.viewerTotalMs[idx] = viewerTotalMs
    this.interFrameMs[idx] =
      this.lastPresentedMs >= 0 ? presentedMs - this.lastPresentedMs : -1
    this.keyframeFlags[idx] = keyframe ? 1 : 0
    this.lastPresentedMs = presentedMs
    this.writeIndex = (idx + 1) % this.capacity
    if (this.filled < this.capacity) {
      this.filled++
    }
  }

  /** reset clears all recorded samples for a fresh measurement window. */
  public reset(): void {
    this.writeIndex = 0
    this.filled = 0
    this.lastPresentedMs = -1
  }

  /** snapshot computes percentiles across all currently buffered frames. */
  public snapshot(): FrameLatencySnapshot {
    const n = this.filled
    let keyframes = 0
    let deltas = 0
    let stallsOver50ms = 0
    const kfDecodes = new Float64Array(n)
    const deltaDecodes = new Float64Array(n)
    let kfCount = 0
    let deltaCount = 0

    for (let i = 0; i < n; i++) {
      if (this.interFrameMs[i]! > 50) {
        stallsOver50ms++
      }
      if (this.keyframeFlags[i] === 1) {
        keyframes++
        kfDecodes[kfCount++] = this.decodeMs[i]!
      } else {
        deltas++
        deltaDecodes[deltaCount++] = this.decodeMs[i]!
      }
    }

    return {
      frames: n,
      keyframes,
      deltas,
      stallsOver50ms,
      ipcMs: summarize(this.ipcMs, n),
      encodeMs: summarize(this.encodeMs, n),
      decodeMs: summarize(this.decodeMs, n),
      keyframeDecodeMs: summarize(kfDecodes, kfCount),
      deltaDecodeMs: summarize(deltaDecodes, deltaCount),
      presentMs: summarize(this.presentMs, n),
      viewerTotalMs: summarize(this.viewerTotalMs, n),
      interFrameMs: summarize(this.interFrameMs, n),
    }
  }
}

/** unixNowUs returns the current wall-clock Unix time in microseconds. */
export function unixNowUs(): number {
  return Math.round((performance.timeOrigin + performance.now()) * 1000)
}
