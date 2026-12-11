import type { SmpteTimebase } from '@s4wave/sdk/timeline/timeline.pb.js'

// NS_PER_SECOND is one second in nanoseconds.
export const NS_PER_SECOND = 1_000_000_000

// nominalFps returns the timebase's integer frame count per timecode second,
// the rational rate rounded to the nearest frame, or 1 for an unset timebase.
export function nominalFps(timebase: SmpteTimebase | undefined): number {
  const num = timebase?.fpsNum ?? 0
  const den = timebase?.fpsDen ?? 0
  if (!num || !den) return 1
  return Math.max(1, Math.floor((num + Math.floor(den / 2)) / den))
}

// formatTimecode formats a timeline offset in nanoseconds as SMPTE
// HH:MM:SS:FF, or HH:MM:SS;FF with drop-frame counting. It computes the same
// frame count as the Go SmpteTimebase.FormatTimecode, so the viewer and the
// timeline-runner show identical timecodes.
export function formatTimecode(
  timebase: SmpteTimebase | undefined,
  timelineNs: number | bigint,
): string {
  // An unset timebase has no frames to count.
  const num = BigInt(timebase?.fpsNum ?? 0)
  const den = BigInt(timebase?.fpsDen ?? 0)
  if (num === 0n || den === 0n) return '00:00:00:00'

  // Convert nanoseconds to whole frames: whole seconds at the nominal rate,
  // then the remainder at the rational rate.
  const fps = BigInt(nominalFps(timebase))
  const second = BigInt(NS_PER_SECOND)
  const ns = toNs(timelineNs) + (timebase?.epochNs ?? 0n)
  let frames = (ns / second) * fps + ((ns % second) * num) / (second * den)

  // Skip the dropped frame numbers of 29.97 and 59.94 drop-frame counting.
  const drop = timebase?.dropFrame ?? false
  if (drop) frames = addDroppedFrames(frames, fps)

  // Split the frame count into hours, minutes, seconds, and frames.
  const ff = frames % fps
  const secs = frames / fps
  const parts = [secs / 3600n, (secs / 60n) % 60n, secs % 60n]
  const hms = parts.map((part) => pad2(part)).join(':')
  return `${hms}${drop ? ';' : ':'}${pad2(ff)}`
}

// addDroppedFrames adds the frame numbers drop-frame counting skips: two per
// minute at 30 fps, four at 60 fps, except every tenth minute.
function addDroppedFrames(frames: bigint, fps: bigint): bigint {
  const perMinute = fps === 60n ? 4n : 2n
  const framesPer10Min = fps * 600n - perMinute * 9n
  const framesPerMin = fps * 60n - perMinute
  const tenMinutes = frames / framesPer10Min
  const rem = frames % framesPer10Min
  const extra =
    rem >= perMinute ? ((rem - perMinute) / framesPerMin) * perMinute : 0n
  return frames + tenMinutes * 9n * perMinute + extra
}

// toNs returns a non-negative whole nanosecond count as a bigint.
function toNs(value: number | bigint): bigint {
  if (typeof value === 'bigint') return value < 0n ? 0n : value
  return BigInt(Math.max(0, Math.floor(value)))
}

// pad2 zero-pads a count to two digits.
function pad2(value: bigint): string {
  return value.toString().padStart(2, '0')
}

// RulerTick is one labelled mark on the timecode ruler. at is its offset in
// nanoseconds and fraction its position from 0 to 1 along the timeline.
export interface RulerTick {
  at: number
  fraction: number
  label: string
}

// RULER_STEPS_SECONDS are the label spacings the ruler picks from, so labels
// fall on round timecodes.
const RULER_STEPS_SECONDS = [
  1, 2, 5, 10, 15, 30, 60, 120, 300, 600, 900, 1800, 3600,
]

// rulerTicks returns the ruler's labelled marks over a timeline of durationNs:
// the smallest round spacing that keeps at most maxTicks intervals, starting
// at zero. A zero duration has the single mark at zero.
export function rulerTicks(
  timebase: SmpteTimebase | undefined,
  durationNs: number,
  maxTicks = 10,
): RulerTick[] {
  // Pick the spacing, falling back to whole hours for very long timelines.
  const seconds = durationNs / NS_PER_SECOND
  const step =
    RULER_STEPS_SECONDS.find((s) => seconds / s <= maxTicks) ??
    3600 * Math.ceil(seconds / 3600 / maxTicks)
  const stepNs = step * NS_PER_SECOND

  // Place a mark at each multiple of the spacing within the duration.
  const ticks: RulerTick[] = []
  for (let at = 0; at <= durationNs; at += stepNs) {
    ticks.push({
      at,
      fraction: durationNs > 0 ? at / durationNs : 0,
      label: formatTimecode(timebase, at),
    })
  }
  return ticks
}

// formatTimebase describes a timebase as its frame rate, such as "29.97 fps
// drop-frame".
export function formatTimebase(timebase: SmpteTimebase | undefined): string {
  const num = timebase?.fpsNum ?? 0
  const den = timebase?.fpsDen ?? 0
  if (!num || !den) return 'No timebase'
  const rate = Math.round((num / den) * 100) / 100
  return `${rate} fps${timebase?.dropFrame ? ' drop-frame' : ''}`
}
