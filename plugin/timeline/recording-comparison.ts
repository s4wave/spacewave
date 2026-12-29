import {
  CurveInterpolation,
  TrackKind,
  type Clip,
  type ControlKeyframe,
  type SmpteTimebase,
  type Track,
} from '@s4wave/sdk/timeline/timeline.pb.js'

import { formatTimecode } from './smpte.js'

// CurvePoint is one evaluated scalar sample on a control curve.
export interface CurvePoint {
  offsetNs: bigint
  value: number
}

// RecordingComparisonPoint pairs one aligned recorded sample with the
// simulated track value evaluated at the same timeline clock offset.
export interface RecordingComparisonPoint {
  offsetNs: bigint
  recorded: number
  simulated?: number
  diff?: number
}

// RecordingComparisonView summarizes a track's aligned recording overlay,
// segmented across missing-data gaps, alongside its largest simulated diff.
export interface RecordingComparisonView {
  sourceKey: string
  label: string
  channel: string
  segments: RecordingComparisonPoint[][]
  gapCount: number
  hasMaxDiff: boolean
  maxDiff: number
  maxDiffOffsetNs: bigint
  maxDiffTime: string
  maxDiffRecorded: number
  maxDiffSimulated: number
}

// evaluateControlKeyframes evaluates an ordered slice of scalar keyframes at
// offsetNs from clip start, matching sdk/timeline/control-lane.go.
export function evaluateControlKeyframes(
  keyframes: readonly ControlKeyframe[],
  offsetNs: bigint,
): number | undefined {
  if (keyframes.length === 0) return undefined
  const first = keyframes[0]
  if (!first) return undefined
  const firstOffset = first.offsetNs ?? 0n
  if (offsetNs <= firstOffset) return first.value ?? 0

  const last = keyframes[keyframes.length - 1]
  if (!last) return undefined
  const lastOffset = last.offsetNs ?? 0n
  if (offsetNs >= lastOffset) return last.value ?? 0

  let idx = 0
  while (idx + 1 < keyframes.length) {
    const next = keyframes[idx + 1]
    if (!next || (next.offsetNs ?? 0n) > offsetNs) break
    idx += 1
  }
  const k0 = keyframes[idx]
  const k1 = keyframes[idx + 1]
  if (!k0 || !k1) return undefined

  const t0 = k0.offsetNs ?? 0n
  const t1 = k1.offsetNs ?? 0n
  const span = Number(t1 - t0)
  if (span <= 0) return k1.value ?? 0

  let u = Number(offsetNs - t0) / span
  const v0 = k0.value ?? 0
  const v1 = k1.value ?? 0
  switch (k0.interpolation) {
    case CurveInterpolation.STEP:
      return v0
    case CurveInterpolation.CUBIC_BEZIER:
      u = u * u * (3 - 2 * u)
      break
    default:
      break
  }
  return v0 + (v1 - v0) * u
}

// evaluateControlClip evaluates clip at timelineOffsetNs when the clip is a
// control clip covering that timestamp.
export function evaluateControlClip(
  clip: Clip,
  timelineOffsetNs: bigint,
): number | undefined {
  if (clip.body?.case !== 'control') return undefined
  const start = clip.startNs ?? 0n
  const duration = clip.durationNs ?? 0n
  if (timelineOffsetNs < start || timelineOffsetNs > start + duration) {
    return undefined
  }
  return evaluateControlKeyframes(
    clip.body.value.keyframes ?? [],
    timelineOffsetNs - start,
  )
}

// evaluateControlTrack evaluates the first unmuted control clip on track that
// covers timelineOffsetNs, matching optional channel when supplied.
export function evaluateControlTrack(
  track: Track,
  timelineOffsetNs: bigint,
  channel?: string,
): number | undefined {
  if (track.muted || track.kind !== TrackKind.CONTROL) return undefined
  for (const clip of track.clips ?? []) {
    if (clip.body?.case !== 'control') continue
    if (channel && clip.body.value.channel !== channel) continue
    const value = evaluateControlClip(clip, timelineOffsetNs)
    if (value !== undefined) return value
  }
  return undefined
}

// sampleControlClipCurve samples a control clip evenly across its duration,
// inserting exact keyframe positions so sharp step edges stay crisp.
export function sampleControlClipCurve(clip: Clip, steps = 24): CurvePoint[] {
  if (clip.body?.case !== 'control') return []
  const keyframes = clip.body.value.keyframes ?? []
  return sampleControlKeyframes(keyframes, clip.durationNs ?? 0n, steps)
}

// sampleControlKeyframes samples ordered keyframes over [0, durationNs].
export function sampleControlKeyframes(
  keyframes: readonly ControlKeyframe[],
  durationNs: bigint,
  steps = 24,
): CurvePoint[] {
  if (keyframes.length === 0) return []
  const sorted = [...keyframes].sort((a, b) => {
    const da = a.offsetNs ?? 0n
    const db = b.offsetNs ?? 0n
    return da < db ? -1 : da > db ? 1 : 0
  })

  const offsets = new Set<bigint>()
  if (durationNs > 0n && steps > 0) {
    for (let i = 0; i <= steps; i += 1) {
      offsets.add((durationNs * BigInt(i)) / BigInt(steps))
    }
  }
  for (const kf of sorted) {
    const t = kf.offsetNs ?? 0n
    offsets.add(t)
    if (kf.interpolation === CurveInterpolation.STEP && t > 0n) {
      offsets.add(t - 1n)
    }
  }
  // Insert pre-step points before any keyframe following a STEP segment.
  for (let i = 0; i + 1 < sorted.length; i += 1) {
    const cur = sorted[i]
    const next = sorted[i + 1]
    if (
      cur?.interpolation === CurveInterpolation.STEP &&
      next &&
      (next.offsetNs ?? 0n) > 0n
    ) {
      offsets.add((next.offsetNs ?? 0n) - 1n)
    }
  }

  const ordered = [...offsets].sort((a, b) => (a < b ? -1 : a > b ? 1 : 0))
  const points: CurvePoint[] = []
  for (const offsetNs of ordered) {
    const value = evaluateControlKeyframes(sorted, offsetNs)
    if (value !== undefined) points.push({ offsetNs, value })
  }
  return points
}

// compareTrackRecording aligns track.recordingRef samples onto the single
// timeline clock, splits missing-data gaps without interpolating across them,
// and computes the maximum absolute difference against the simulated track.
export function compareTrackRecording(
  track: Track,
  timebase?: SmpteTimebase,
): RecordingComparisonView | null {
  const ref = track.recordingRef
  if (!ref || !ref.sourceKey) return null

  const clockOffset = ref.clockOffsetNs ?? 0n
  const maxGap = ref.maxGapNs ?? 0n
  const channel = ref.channel ?? ''
  const segments: RecordingComparisonPoint[][] = []
  let current: RecordingComparisonPoint[] = []
  let prevT = 0n
  let gapCount = 0
  let hasMaxDiff = false
  let maxDiff = 0
  let maxDiffOffsetNs = 0n
  let maxDiffRecorded = 0
  let maxDiffSimulated = 0

  const flush = () => {
    if (current.length === 0) return
    segments.push(current)
    current = []
  }

  for (const sample of ref.samples ?? []) {
    const t = (sample.offsetNs ?? 0n) + clockOffset
    if (!sample.present) {
      if (current.length > 0) {
        flush()
        gapCount += 1
      }
      continue
    }
    if (current.length > 0 && maxGap > 0n && t - prevT > maxGap) {
      flush()
      gapCount += 1
    }

    const recorded = sample.value ?? 0
    const simulated = evaluateControlTrack(track, t, channel || undefined)
    const point: RecordingComparisonPoint = { offsetNs: t, recorded }
    if (simulated !== undefined) {
      const diff = Math.abs(recorded - simulated)
      point.simulated = simulated
      point.diff = diff
      if (!hasMaxDiff || diff > maxDiff) {
        hasMaxDiff = true
        maxDiff = diff
        maxDiffOffsetNs = t
        maxDiffRecorded = recorded
        maxDiffSimulated = simulated
      }
    }
    current.push(point)
    prevT = t
  }
  flush()

  return {
    sourceKey: ref.sourceKey,
    label: ref.label || ref.sourceKey,
    channel,
    segments,
    gapCount,
    hasMaxDiff,
    maxDiff,
    maxDiffOffsetNs,
    maxDiffTime: formatTimecode(
      timebase,
      maxDiffOffsetNs < 0n ? 0n : maxDiffOffsetNs,
    ),
    maxDiffRecorded,
    maxDiffSimulated,
  }
}

// RecordingSampleAtView describes one scrubbed timeline offset against a
// Track's recording reference, returning either a real recorded sample or an
// explicit gap without fabricating interpolated observations.
export type RecordingSampleAtView =
  | {
      kind: 'sample'
      sourceKey: string
      label: string
      channel: string
      offsetNs: bigint
      sampleOffsetNs: bigint
      exactMatch: boolean
      recorded: number
      simulated?: number
    }
  | {
      kind: 'gap'
      sourceKey: string
      label: string
      channel: string
      offsetNs: bigint
      lastObservedOffsetNs?: bigint
      lastRecorded?: number
      simulated?: number
    }

// recordingSampleAt evaluates track's linked recording at atNs on the single
// timeline clock without interpolating across missing samples. It mirrors Go
// sdk/timeline.EvaluateRecordingAt.
export function recordingSampleAt(
  track: Track,
  atNs: bigint,
): RecordingSampleAtView | null {
  // Return null when no recording reference is attached.
  const ref = track.recordingRef
  if (!ref || !ref.sourceKey) return null
  const clockOffset = ref.clockOffsetNs ?? 0n
  const maxGap = ref.maxGapNs ?? 0n
  const channel = ref.channel ?? ''
  const label = ref.label || ref.sourceKey
  const simulated = evaluateControlTrack(track, atNs, channel || undefined)

  // Scan aligned samples for an exact hit, contiguous present coverage, or gap.
  let havePrev = false
  let prevT = 0n
  let prevVal = 0
  let gapAfter = false
  for (const sample of ref.samples ?? []) {
    const t = (sample.offsetNs ?? 0n) + clockOffset
    if (!sample.present) {
      if (t < atNs) {
        gapAfter = true
        continue
      }
      break
    }
    if (t === atNs) {
      return {
        kind: 'sample',
        sourceKey: ref.sourceKey,
        label,
        channel,
        offsetNs: atNs,
        sampleOffsetNs: t,
        exactMatch: true,
        recorded: sample.value ?? 0,
        simulated,
      }
    }
    if (t < atNs) {
      havePrev = true
      prevT = t
      prevVal = sample.value ?? 0
      gapAfter = false
      continue
    }
    if (havePrev && !gapAfter && (maxGap <= 0n || t - prevT <= maxGap)) {
      return {
        kind: 'sample',
        sourceKey: ref.sourceKey,
        label,
        channel,
        offsetNs: atNs,
        sampleOffsetNs: prevT,
        exactMatch: false,
        recorded: prevVal,
        simulated,
      }
    }
    break
  }

  // Return an explicit gap with the last real observation before atNs, if any.
  return {
    kind: 'gap',
    sourceKey: ref.sourceKey,
    label,
    channel,
    offsetNs: atNs,
    lastObservedOffsetNs: havePrev ? prevT : undefined,
    lastRecorded: havePrev ? prevVal : undefined,
    simulated,
  }
}
