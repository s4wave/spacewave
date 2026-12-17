import {
  PanelUnit,
  type LabelSet,
  type Sample,
  type Series,
  type TargetInfo,
} from '@s4wave/sdk/prom/prom.pb.js'
import type { PromTargets } from '@s4wave/sdk/prom/prom.js'
import { isTargetStale, labelValue } from '@s4wave/sdk/prom/prom.js'

// TimeRange is one of the Dashboard's time range presets.
export interface TimeRange {
  id: string
  ms: number
}

// timeRanges are the presets in display order.
export const timeRanges: readonly TimeRange[] = [
  { id: '15m', ms: 15 * 60_000 },
  { id: '1h', ms: 60 * 60_000 },
  { id: '6h', ms: 6 * 60 * 60_000 },
  { id: '24h', ms: 24 * 60 * 60_000 },
  { id: '7d', ms: 7 * 24 * 60 * 60_000 },
]

// defaultTimeRange is the range of a Dashboard path that specifies no range.
export const defaultTimeRange = timeRanges[1]

// clockPeriodMs is how often the viewers advance the wall clock that moves a
// silent target to stale and ages "scraped ago" text.
export const clockPeriodMs = 5_000

// parseTimeRange reads the time range from a viewer path such as /6h.
export function parseTimeRange(path: string): TimeRange {
  const id = path.replace(/^\/+|\/+$/g, '')
  return timeRanges.find((r) => r.id === id) ?? defaultTimeRange
}

// seriesPalette is the categorical palette of chart lines, validated against
// the app's dark surface. Series take colors in this order and never cycle.
export const seriesPalette: readonly string[] = [
  '#3987e5',
  '#d95926',
  '#199e70',
  '#c98500',
  '#d55181',
  '#008300',
  '#9085e9',
  '#e66767',
]

// overflowColor draws series past the palette's end.
export const overflowColor = '#6b6b6b'

// seriesColor returns the color of the series at index.
export function seriesColor(index: number): string {
  return seriesPalette[index] ?? overflowColor
}

// panelStepMs returns the step of a range query over rangeMs drawn widthPx
// wide: one point per pixel, but no finer than minStepMs.
export function panelStepMs(
  rangeMs: number,
  widthPx: number,
  minStepMs: number,
): number {
  const perPixel = Math.ceil(rangeMs / Math.max(widthPx, 1))
  return Math.max(perPixel, minStepMs, 1000)
}

// latestScrapeMs returns the time of the latest scrape any of targets
// committed, or 0 when none has.
export function latestScrapeMs(targets: Iterable<TargetInfo>): number {
  let latest = 0
  for (const info of targets) {
    latest = Math.max(latest, Number(info.status?.lastScrapeMs ?? 0n))
  }
  return latest
}

// offlineNote is the header note while this Device is offline. The answers
// come from this Device's copy of the World, which holds the samples synced
// until latestMs.
export function offlineNote(latestMs: number): string {
  if (latestMs === 0) return 'Offline: showing the samples this Device synced'
  return `Offline: showing samples synced until ${formatClock(latestMs)}`
}

// minScrapeIntervalMs returns the shortest scrape interval among targets,
// or 15 seconds when there are none.
export function minScrapeIntervalMs(targets: PromTargets | null): number {
  let min = 0
  for (const info of targets?.values() ?? []) {
    const interval = info.meta?.scrape?.intervalMs || 15_000
    if (min === 0 || interval < min) min = interval
  }
  return min || 15_000
}

// seriesLabels returns the parts that name each series: the values of the
// labels that tell the series apart, in label order, such as forge and
// /mnt/persist. A label whose value repeats a kept label's value on every
// series, as instance often repeats host, adds nothing and is dropped, as is
// an instance that is a kept label's value with a port. With nothing to tell
// apart, a series is named by its metric, else by all its label values.
export function seriesLabels(series: readonly Series[]): string[][] {
  // Find the labels whose values differ among the series.
  const values = new Map<string, Set<string>>()
  for (const s of series) {
    for (const l of s.labels?.labels ?? []) {
      const name = l.name ?? ''
      let set = values.get(name)
      if (!set) {
        set = new Set()
        values.set(name, set)
      }
      set.add(l.value ?? '')
    }
  }
  const distinct = [...values.entries()]
    .filter(([, set]) => set.size > 1)
    .map(([name]) => name)

  // Drop each label that repeats an earlier kept one on every series.
  const kept: string[] = []
  for (const name of distinct) {
    const redundant = kept.some((other) =>
      series.every((s) =>
        sameHost(labelValue(s.labels, other), labelValue(s.labels, name)),
      ),
    )
    if (!redundant) kept.push(name)
  }

  return series.map((s) => {
    if (kept.length === 0) {
      const metric = labelValue(s.labels, '__name__')
      if (metric) return [metric]
      const all = (s.labels?.labels ?? []).map((l) => l.value ?? '')
      return all.length > 0 ? all : ['value']
    }
    return kept.map((name) => labelValue(s.labels, name)).filter(Boolean)
  })
}

// sameHost reports whether a and b name the same thing: equal, or one is the
// other with a :port suffix, as a scrape instance is its host with a port.
function sameHost(a: string, b: string): boolean {
  if (a === b) return true
  const bare = (v: string) => v.replace(/:\d+$/, '')
  return bare(a) === bare(b)
}

// seriesNames returns a name for each series, its label parts joined.
export function seriesNames(series: readonly Series[]): string[] {
  return seriesLabels(series).map((parts) => parts.join(' · '))
}

// formatLabels writes a label set in PromQL selector form.
export function formatLabels(set: LabelSet | undefined): string {
  const labels = set?.labels ?? []
  if (labels.length === 0) return '{}'
  return `{${labels.map((l) => labelMatcher(l.name ?? '', l.value ?? '')).join(', ')}}`
}

// labelMatcher writes name="value" with the value quoted as a PromQL string:
// backslash, double quote and newline escaped, so the selector parses back to
// the same value.
function labelMatcher(name: string, value: string): string {
  const quoted = value
    .replaceAll('\\', '\\\\')
    .replaceAll('"', '\\"')
    .replaceAll('\n', '\\n')
  return `${name}="${quoted}"`
}

// staleTargets returns the stale targets whose labels every series of
// series carries, so the panel can name them.
export function staleTargets(
  targets: PromTargets | null,
  series: readonly Series[],
  nowMs: number,
): string[] {
  const out: string[] = []
  for (const [key, info] of targets ?? []) {
    if (!isTargetStale(info, nowMs)) continue
    const own = info.meta?.labels?.labels ?? []
    const matches = series.some((s) =>
      own.every((l) => labelValue(s.labels, l.name ?? '') === l.value),
    )
    if (matches) out.push(key)
  }
  return out
}

// targetName returns a short name for a target object key.
export function targetName(objectKey: string): string {
  return objectKey.replace(/^prom\/target\//, '')
}

// formatValue formats value in unit for a label or readout.
export function formatValue(value: number, unit: PanelUnit): string {
  if (!Number.isFinite(value)) return String(value)
  switch (unit) {
    case PanelUnit.PERCENT:
      return `${trim(value)}%`
    case PanelUnit.BYTES:
      return formatBytes(value)
    case PanelUnit.BYTES_PER_SECOND:
      return `${formatBytes(value)}/s`
    case PanelUnit.SECONDS:
      return formatSeconds(value)
    case PanelUnit.CELSIUS:
      return `${trim(value)} °C`
    default:
      return formatPlain(value)
  }
}

// trim rounds value to at most three significant decimals.
function trim(value: number): string {
  const abs = Math.abs(value)
  const digits = abs >= 100 ? 0 : abs >= 10 ? 1 : 2
  return value.toFixed(digits).replace(/\.?0+$/, '')
}

// byteUnits are the binary size prefixes.
const byteUnits = ['B', 'KiB', 'MiB', 'GiB', 'TiB', 'PiB']

// formatBytes formats a size with a binary prefix.
function formatBytes(value: number): string {
  let i = 0
  let v = value
  while (Math.abs(v) >= 1024 && i < byteUnits.length - 1) {
    v /= 1024
    i++
  }
  return `${trim(v)} ${byteUnits[i]}`
}

// formatSeconds formats a duration from microseconds to days.
function formatSeconds(value: number): string {
  const abs = Math.abs(value)
  if (abs === 0) return '0 s'
  if (abs < 1e-3) return `${trim(value * 1e6)} µs`
  if (abs < 1) return `${trim(value * 1e3)} ms`
  if (abs < 120) return `${trim(value)} s`
  if (abs < 7200) return `${trim(value / 60)} min`
  if (abs < 172800) return `${trim(value / 3600)} h`
  return `${trim(value / 86400)} d`
}

// formatPlain formats a unitless value with an SI suffix past a thousand.
function formatPlain(value: number): string {
  const abs = Math.abs(value)
  if (abs >= 1e9) return `${trim(value / 1e9)}G`
  if (abs >= 1e6) return `${trim(value / 1e6)}M`
  if (abs >= 1e3) return `${trim(value / 1e3)}k`
  return trim(value)
}

// formatClock formats a Unix millisecond time as a local time of day, with
// the date when the range spans more than a day.
export function formatClock(ms: number, withDate = false): string {
  const d = new Date(ms)
  const time = d.toLocaleTimeString([], { hour: '2-digit', minute: '2-digit' })
  if (!withDate) return time
  return `${d.toLocaleDateString([], { month: 'short', day: 'numeric' })} ${time}`
}

// formatAgo formats the time since ms as a short age such as 41m.
export function formatAgo(ms: number, nowMs: number): string {
  const s = Math.max(0, Math.round((nowMs - ms) / 1000))
  if (s < 90) return `${s}s`
  const m = Math.round(s / 60)
  if (m < 90) return `${m}m`
  const h = Math.round(m / 60)
  if (h < 48) return `${h}h`
  return `${Math.round(h / 24)}d`
}

// niceTicks returns about count evenly spaced round values that cover min
// to max: the first tick is at or below min and the last at or above max,
// so every value plots inside the axis. Steps are 1, 2, 2.5 or 5 times a
// power of ten.
export function niceTicks(min: number, max: number, count: number): number[] {
  if (!(max > min)) return [min]
  const raw = (max - min) / count
  const mag = 10 ** Math.floor(Math.log10(raw))
  const step =
    [1, 2, 2.5, 5, 10].map((m) => m * mag).find((s) => s >= raw * 0.999) ?? raw
  const first = Math.floor(min / step + 1e-9)
  const last = Math.ceil(max / step - 1e-9)
  const ticks: number[] = []
  for (let i = first; i <= last; i++) {
    // Multiply rather than accumulate, so steps such as 0.1 stay exact.
    const v = Number((i * step).toPrecision(12))
    ticks.push(Object.is(v, -0) ? 0 : v)
  }
  return ticks
}

// axisHeadroom is the share of the data's span added above its maximum, so
// a line at the maximum does not run along the top edge.
const axisHeadroom = 0.04

// axisTicks returns the y axis ticks for values from min to max in unit,
// covering both with headroom. Sizes step in round amounts of one binary
// prefix, so a GiB axis reads 0, 2.5, 5, 7.5, 10 GiB. A percentage that stays
// within 0 to 100 never runs past 100%.
export function axisTicks(
  min: number,
  max: number,
  unit: PanelUnit,
  count = 4,
): number[] {
  if (!(max > min)) max = min + 1
  let top = max + (max - min) * axisHeadroom
  if (unit === PanelUnit.PERCENT && max <= 100 && top > 100) top = 100
  const bottom = min < 0 ? min - (max - min) * axisHeadroom : min
  if (unit !== PanelUnit.BYTES && unit !== PanelUnit.BYTES_PER_SECOND) {
    return niceTicks(bottom, top, count)
  }
  const scale = 1024 ** binaryExponent(Math.max(Math.abs(bottom), top))
  return niceTicks(bottom / scale, top / scale, count).map((v) => v * scale)
}

// binaryExponent returns the binary prefix index that formatBytes uses for
// value: 0 for bytes, 1 for KiB and so on.
function binaryExponent(value: number): number {
  let i = 0
  while (value >= 1024 && i < byteUnits.length - 1) {
    value /= 1024
    i++
  }
  return i
}

// timeStepsMs are the round intervals the time axis labels at.
const timeStepsMs = [
  1, 2, 5, 10, 15, 30, 60, 120, 180, 360, 720, 1440, 2880, 10080,
].map((m) => m * 60_000)

// timeTicks returns round local times between startMs and endMs, at most
// maxCount of them, such as every 15 minutes on the quarter hour.
export function timeTicks(
  startMs: number,
  endMs: number,
  maxCount: number,
): number[] {
  const span = endMs - startMs
  if (!(span > 0) || maxCount < 1) return []
  const step =
    timeStepsMs.find((s) => span / s <= maxCount) ??
    timeStepsMs[timeStepsMs.length - 1]
  // Align to local midnight: the zone offset at startMs shifts the grid.
  const offset = new Date(startMs).getTimezoneOffset() * 60_000
  const ticks: number[] = []
  let t = Math.ceil((startMs - offset) / step) * step + offset
  for (; t <= endMs; t += step) ticks.push(t)
  return ticks
}

// FillLevel is how full a percentage gauge reads: normal below 75%, warn
// from 75% and critical from 90%.
export type FillLevel = 'normal' | 'warn' | 'critical'

// fillLevel returns the level of a percentage.
export function fillLevel(percent: number): FillLevel {
  if (percent >= 90) return 'critical'
  if (percent >= 75) return 'warn'
  return 'normal'
}

// dashboardName returns a Dashboard's name from its object key, such as hosts
// for prom/dashboard/hosts.
export function dashboardName(objectKey: string): string {
  return objectKey.replace(/\/+$/, '').split('/').pop() || objectKey
}

// formatClockSeconds formats a Unix millisecond time as a local time of day
// to the second, with the date when withDate is set.
export function formatClockSeconds(ms: number, withDate = false): string {
  const d = new Date(ms)
  const time = d.toLocaleTimeString([], {
    hour: '2-digit',
    minute: '2-digit',
    second: '2-digit',
  })
  if (!withDate) return time
  return `${d.toLocaleDateString([], { month: 'short', day: 'numeric' })} ${time}`
}

// shortPeer returns the last characters of a peer ID.
export function shortPeer(peerId: string): string {
  return peerId.length > 8 ? `…${peerId.slice(-8)}` : peerId
}

// sampleAt returns the latest sample of s at or before ms, or the last one
// when ms is null.
export function sampleAt(s: Series, ms: number | null): Sample | undefined {
  const samples = s.samples ?? []
  if (ms === null) return samples[samples.length - 1]
  // Samples are in time order: find the last one at or before ms.
  let lo = 0
  let hi = samples.length
  while (lo < hi) {
    const mid = (lo + hi) >> 1
    if (Number(samples[mid].timeMs ?? 0n) <= ms) lo = mid + 1
    else hi = mid
  }
  return lo > 0 ? samples[lo - 1] : undefined
}
