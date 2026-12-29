import { useEffect, useMemo, useState } from 'react'

import { ObservationStatus } from '../../sdk/scene/posetrack/posetrack.pb.js'
import type { PlayheadClock } from './playhead-clock.js'
import {
  buildPoseGapReplay,
  poseReplayAt,
  type PoseReplaySeries,
} from './pose-gap-replay.js'

// SVG_EXTENT is the normalized coordinate span used inside the replay SVG.
const SVG_EXTENT = 100

// PoseGapReplayBand visualizes Phase 7 per-source readings and their separate
// estimate through tracking gaps without inventing missing observations.
export function PoseGapReplayBand({
  series,
  durationNs,
  clock,
}: {
  series: PoseReplaySeries
  durationNs: number
  clock: PlayheadClock
}) {
  const [timeNs, setTimeNs] = useState(() => clock.time())
  useEffect(() => {
    const sync = () => setTimeNs(clock.time())
    sync()
    return clock.subscribeTicks(sync)
  }, [clock])

  const view = useMemo(() => buildPoseGapReplay(series), [series])
  const snap = useMemo(
    () => poseReplayAt(series, BigInt(Math.round(Math.max(0, timeNs)))),
    [series, timeNs],
  )
  const values = [
    ...view.sources.flatMap((s) =>
      s.segments.flatMap((seg) => seg.map((p) => p.value)),
    ),
    ...view.estimatePoints.map((p) => p.value),
  ]
  const minVal = values.length > 0 ? Math.min(...values) : 0
  const maxVal = values.length > 0 ? Math.max(...values) : 1
  const spanY = maxVal > minVal ? maxVal - minVal : 1
  const toX = (ns: bigint) =>
    durationNs > 0
      ? Math.max(0, Math.min(1, Number(ns) / durationNs)) * SVG_EXTENT
      : 0
  const toY = (v: number) => (1 - (v - minVal) / spanY) * SVG_EXTENT
  const estPoints = view.estimatePoints
    .map((pt) => `${toX(pt.offsetNs)},${toY(pt.value)}`)
    .join(' ')
  const obsBySource = new Map(
    (snap?.comparison.observations ?? []).map((o) => [o.source ?? '', o]),
  )

  return (
    <div
      data-testid="pose-gap-replay"
      className="border-border bg-background-secondary/50 border-t px-2 py-1.5 text-xs"
    >
      <div className="mb-1 flex flex-wrap items-center justify-between gap-2">
        <span data-testid="pose-estimate-label" className="text-foreground font-medium">
          {snap?.estimateLabel ?? `Estimate (${view.estimateRule})`}
        </span>
        <div className="flex flex-wrap items-center gap-3">
          {series.sources.map((source) => {
            const obs = obsBySource.get(source)
            const observed = obs?.status === ObservationStatus.OBSERVED
            return (
              <span
                key={source}
                data-testid={`pose-readout-${source}`}
                className={observed ? 'text-success' : 'text-text-muted'}
              >
                {source}: {observed ? 'Observed' : 'No reading'}
              </span>
            )
          })}
        </div>
      </div>
      <svg
        aria-label={`Pose replay for ${view.frameKey}`}
        viewBox={`0 0 ${SVG_EXTENT} ${SVG_EXTENT}`}
        preserveAspectRatio="none"
        className="border-border bg-background h-14 w-full rounded border"
      >
        {view.sources.map((src) =>
          src.segments.map((segment, segIndex) => {
            if (segment.length === 1) {
              const pt = segment[0]!
              return (
                <circle
                  key={`${src.source}-${segIndex}`}
                  data-testid={`pose-source-${src.source}-${segIndex}`}
                  cx={toX(pt.offsetNs)}
                  cy={toY(pt.value)}
                  r={3}
                  vectorEffect="non-scaling-stroke"
                  className="fill-success stroke-success"
                />
              )
            }
            const pts = segment
              .map((pt) => `${toX(pt.offsetNs)},${toY(pt.value)}`)
              .join(' ')
            return (
              <polyline
                key={`${src.source}-${segIndex}`}
                data-testid={`pose-source-${src.source}-${segIndex}`}
                fill="none"
                stroke="currentColor"
                strokeWidth="1.5"
                vectorEffect="non-scaling-stroke"
                className="text-success"
                points={pts}
              />
            )
          }),
        )}
        {view.estimatePoints.length > 1 && (
          <polyline
            data-testid="pose-estimate-curve"
            fill="none"
            stroke="currentColor"
            strokeWidth="2"
            strokeDasharray="4 2"
            vectorEffect="non-scaling-stroke"
            className="text-brand"
            points={estPoints}
          />
        )}
      </svg>
    </div>
  )
}
