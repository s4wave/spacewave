import {
  ObservationStatus,
  type PoseComparison,
} from '../../sdk/scene/posetrack/posetrack.pb.js'
import {
  comparePosesAt,
  type EstimateSample,
  type ObservationSample,
} from '../scene/pose-compare.js'

// NS_PER_MS converts nanoseconds to milliseconds for Phase 7 comparisons.
const NS_PER_MS = 1_000_000

// PoseGapReplayFrame holds raw source observations and separate estimates at
// one timeline offset.
export interface PoseGapReplayFrame {
  offsetNs: bigint
  observations: ObservationSample[]
  estimates: EstimateSample[]
}

// PoseReplaySeries groups ordered replay frames for one SpatialFrame across
// named raw sources and one derived estimate rule.
export interface PoseReplaySeries {
  frameKey: string
  sources: string[]
  estimateRule: string
  staleAfterMs?: number
  frames: PoseGapReplayFrame[]
}

// PoseScalarPoint is one evaluated X coordinate at a timeline offset.
export interface PoseScalarPoint {
  offsetNs: bigint
  value: number
}

// PoseGapReplayView holds gapped per-source segments, estimate points, and
// tracking gap intervals derived from Phase 7 PoseComparison records.
export interface PoseGapReplayView {
  frameKey: string
  sources: Array<{
    source: string
    segments: PoseScalarPoint[][]
    gapCount: number
  }>
  estimatePoints: PoseScalarPoint[]
  estimateGapIntervals: Array<{ startNs: bigint; endNs: bigint }>
  estimateRule: string
}

// PoseReplaySnapshot is the evaluated Phase 7 comparison at one timeline time.
export interface PoseReplaySnapshot {
  offsetNs: bigint
  comparison: PoseComparison
  inGap: boolean
  estimateLabel: string
}

// buildPoseGapReplay evaluates Phase 7 comparePosesAt on every frame, leaving
// raw source gaps disconnected whenever a source is ABSENT or STALE.
export function buildPoseGapReplay(series: PoseReplaySeries): PoseGapReplayView {
  const ordered = [...series.frames].sort((a, b) =>
    a.offsetNs < b.offsetNs ? -1 : a.offsetNs > b.offsetNs ? 1 : 0,
  )
  const sourceStates = new Map<
    string,
    { segments: PoseScalarPoint[][]; current: PoseScalarPoint[]; gapCount: number }
  >()
  for (const name of series.sources) {
    sourceStates.set(name, { segments: [], current: [], gapCount: 0 })
  }

  const estimatePoints: PoseScalarPoint[] = []
  const estimateGapIntervals: Array<{ startNs: bigint; endNs: bigint }> = []
  let activeGapStart: bigint | null = null
  let prevOffset = 0n

  for (const frame of ordered) {
    const pinnedMs = Number(frame.offsetNs) / NS_PER_MS
    const cmp = comparePosesAt(
      series.frameKey,
      pinnedMs,
      frame.observations,
      frame.estimates,
      series.staleAfterMs,
    )
    const obsBySource = new Map(
      (cmp.observations ?? []).map((o) => [o.source ?? '', o]),
    )

    let frameInGap = false
    for (const name of series.sources) {
      const state = sourceStates.get(name)!
      const obs = obsBySource.get(name)
      const x = obs?.transform?.position?.x
      if (
        obs?.status === ObservationStatus.OBSERVED &&
        obs.transform !== undefined &&
        x !== undefined
      ) {
        state.current.push({ offsetNs: frame.offsetNs, value: x })
      } else {
        frameInGap = true
        if (state.current.length > 0) {
          state.segments.push(state.current)
          state.current = []
          state.gapCount += 1
        }
      }
    }

    const est = cmp.estimates?.[0]
    const estX = est?.transform?.position?.x
    if (est?.transform !== undefined && estX !== undefined) {
      estimatePoints.push({ offsetNs: frame.offsetNs, value: estX })
    }
    if (frameInGap && activeGapStart === null) {
      activeGapStart = frame.offsetNs
    } else if (!frameInGap && activeGapStart !== null) {
      estimateGapIntervals.push({ startNs: activeGapStart, endNs: prevOffset })
      activeGapStart = null
    }
    prevOffset = frame.offsetNs
  }

  if (activeGapStart !== null) {
    estimateGapIntervals.push({ startNs: activeGapStart, endNs: prevOffset })
  }
  const sources = series.sources.map((source) => {
    const state = sourceStates.get(source)!
    if (state.current.length > 0) {
      state.segments.push(state.current)
    }
    return {
      source,
      segments: state.segments,
      gapCount: state.gapCount,
    }
  })

  return {
    frameKey: series.frameKey,
    sources,
    estimatePoints,
    estimateGapIntervals,
    estimateRule: series.estimateRule,
  }
}

// poseReplayAt evaluates the nearest frame at or before atNs (or the first
// frame) and labels the estimate when any raw source is in a tracking gap.
export function poseReplayAt(
  series: PoseReplaySeries,
  atNs: bigint,
): PoseReplaySnapshot | null {
  if (series.frames.length === 0) return null
  const ordered = [...series.frames].sort((a, b) =>
    a.offsetNs < b.offsetNs ? -1 : a.offsetNs > b.offsetNs ? 1 : 0,
  )
  let picked = ordered[0]!
  for (const frame of ordered) {
    if (frame.offsetNs <= atNs) {
      picked = frame
    } else {
      break
    }
  }
  const pinnedMs = Number(picked.offsetNs) / NS_PER_MS
  const comparison = comparePosesAt(
    series.frameKey,
    pinnedMs,
    picked.observations,
    picked.estimates,
    series.staleAfterMs,
  )
  const obsBySource = new Map(
    (comparison.observations ?? []).map((o) => [o.source ?? '', o]),
  )
  const inGap = series.sources.some(
    (s) => obsBySource.get(s)?.status !== ObservationStatus.OBSERVED,
  )
  const estimateLabel = inGap
    ? `Estimate (${series.estimateRule}) through tracking gap`
    : `Estimate (${series.estimateRule})`
  return {
    offsetNs: picked.offsetNs,
    comparison,
    inGap,
    estimateLabel,
  }
}
