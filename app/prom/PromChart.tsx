import { useCallback, useId, useMemo, useState, type PointerEvent } from 'react'

import type { PanelUnit, Series } from '@s4wave/sdk/prom/prom.pb.js'

import {
  axisTicks,
  formatClock,
  formatClockSeconds,
  formatValue,
  sampleAt,
  seriesColor,
  timeTicks,
} from './prom-view.js'

// chartHeight is the height of every chart, so panels never shift as they
// load. The panel's placeholders match it with h-40.
const chartHeight = 160

// marginBottom and marginTop are the margins around the plot area for the
// time axis and the top tick's label. marginRight keeps the last point's
// hover dot inside the chart.
const marginBottom = 20
const marginTop = 8
const marginRight = 4

// tickCharPx is the width of one 12px tabular axis character, from which the
// left margin fits the longest y label.
const tickCharPx = 6.8

// tooltipRows is the most series the hover tooltip lists.
const tooltipRows = 8

// tooltipWidth is the hover tooltip's width, w-50, for flipping it left of
// the crosshair near the right edge.
const tooltipWidth = 200

export interface PromChartProps {
  // series holds the range query's series in legend order.
  series: readonly Series[]
  // names holds each series' legend name.
  names: readonly string[]
  // hidden holds the indexes of series the legend turned off.
  hidden: ReadonlySet<number>
  startMs: number
  endMs: number
  // stepMs is the query step: samples sit on startMs plus whole steps, and
  // a line breaks where samples are more than one step apart.
  stepMs: number
  unit: PanelUnit
  width: number
  // hoverMs is the Dashboard's shared hover time, or null.
  hoverMs: number | null
  onHover: (ms: number | null) => void
}

// PromChart draws a range query as SVG lines over soft area fills, with one
// y axis, a time axis and the Dashboard's shared hover crosshair. The chart
// under the pointer also shows a tooltip with the hovered sample time and
// each shown series' value. A step of the range over the width gives at most
// one point per pixel, so SVG paths stay small.
export function PromChart({
  series,
  names,
  hidden,
  startMs,
  endMs,
  stepMs,
  unit,
  width,
  hoverMs,
  onHover,
}: PromChartProps) {
  const gradientId = useId()
  const [pointerInside, setPointerInside] = useState(false)

  // Fit the y axis to the shown series with headroom, starting at zero for
  // positive data.
  const yTicks = useMemo(() => {
    let min = 0
    let max = 0
    series.forEach((s, i) => {
      if (hidden.has(i)) return
      for (const sample of s.samples ?? []) {
        const v = sample.value ?? 0
        if (!Number.isFinite(v)) continue
        min = Math.min(min, v)
        max = Math.max(max, v)
      }
    })
    return axisTicks(min, max, unit)
  }, [series, hidden, unit])
  const yLabels = useMemo(
    () => yTicks.map((v) => formatValue(v, unit)),
    [yTicks, unit],
  )
  const marginLeft = Math.ceil(
    Math.max(28, ...yLabels.map((l) => l.length * tickCharPx)) + 10,
  )
  const plotWidth = Math.max(width - marginLeft - marginRight, 1)
  const plotHeight = chartHeight - marginBottom - marginTop
  const yMin = yTicks[0]
  const yMax = Math.max(yTicks[yTicks.length - 1], yMin + 1e-9)
  const x = useCallback(
    (ms: number) =>
      marginLeft + ((ms - startMs) / (endMs - startMs)) * plotWidth,
    [startMs, endMs, plotWidth, marginLeft],
  )
  const y = useCallback(
    (v: number) => marginTop + (1 - (v - yMin) / (yMax - yMin)) * plotHeight,
    [yMin, yMax, plotHeight],
  )
  const baseline = y(Math.min(Math.max(0, yMin), yMax))

  // Draw each series as one line, broken where samples are missing, and an
  // area from each unbroken run down to the zero line.
  const paths = useMemo(
    () =>
      series.map((s) => {
        let line = ''
        let area = ''
        let run: string[] = []
        let runStart = 0
        let runEnd = 0
        const closeRun = () => {
          if (run.length > 1) {
            area += `M${runStart.toFixed(1)},${baseline.toFixed(1)}L${run.join('L')}L${runEnd.toFixed(1)},${baseline.toFixed(1)}Z`
          }
          run = []
        }
        let prev = -Infinity
        for (const sample of s.samples ?? []) {
          const t = Number(sample.timeMs ?? 0n)
          const v = sample.value ?? 0
          if (!Number.isFinite(v)) {
            prev = -Infinity
            continue
          }
          const px = x(t)
          const point = `${px.toFixed(1)},${y(v).toFixed(1)}`
          const gap = t - prev > stepMs * 1.5
          if (gap) closeRun()
          if (run.length === 0) runStart = px
          line += `${gap ? 'M' : 'L'}${point}`
          run.push(point)
          runEnd = px
          prev = t
        }
        closeRun()
        return { line, area }
      }),
    [series, stepMs, x, y, baseline],
  )

  // Label the time axis at round local times, leaving out a label that
  // would run past either edge.
  const withDate = endMs - startMs > 24 * 60 * 60_000
  const xTicks = useMemo(() => {
    const labelPx = withDate ? 104 : 72
    const maxCount = Math.max(2, Math.floor(plotWidth / (labelPx + 24)))
    return timeTicks(startMs, endMs, maxCount).filter((ms) => {
      const px = marginLeft + ((ms - startMs) / (endMs - startMs)) * plotWidth
      return px - labelPx / 2 >= 0 && px + labelPx / 2 <= width
    })
  }, [startMs, endMs, plotWidth, marginLeft, width, withDate])

  // Report the hovered time to the Dashboard, snapped to the nearest step
  // so it names a sample time exactly.
  const handleMove = useCallback(
    (e: PointerEvent<SVGSVGElement>) => {
      const rect = e.currentTarget.getBoundingClientRect()
      const px = e.clientX - rect.left - marginLeft
      if (px < 0 || px > plotWidth) {
        onHover(null)
        return
      }
      const ms = startMs + (px / plotWidth) * (endMs - startMs)
      const step = Math.max(stepMs, 1)
      onHover(
        Math.min(endMs, startMs + Math.round((ms - startMs) / step) * step),
      )
    },
    [onHover, startMs, endMs, stepMs, plotWidth, marginLeft],
  )
  const handleEnter = useCallback(() => setPointerInside(true), [])
  const handleLeave = useCallback(() => {
    setPointerInside(false)
    onHover(null)
  }, [onHover])

  const showHover = hoverMs !== null && hoverMs >= startMs && hoverMs <= endMs
  const hoverX = showHover ? x(hoverMs) : 0
  const hovered = showHover
    ? series.flatMap((s, i) => {
        if (hidden.has(i)) return []
        const sample = sampleAt(s, hoverMs)
        const v = sample?.value
        // A sample older than a step and a half belongs to a gap.
        if (
          !sample ||
          v === undefined ||
          !Number.isFinite(v) ||
          hoverMs - Number(sample.timeMs ?? 0n) > stepMs * 1.5
        ) {
          return []
        }
        return [{ index: i, value: v }]
      })
    : []
  const tooltipLeft =
    hoverX + 12 + tooltipWidth > width
      ? hoverX - 12 - tooltipWidth
      : hoverX + 12
  const areaOpacity = series.length - hidden.size > 3 ? 0.08 : 0.22

  return (
    <div className="relative">
      <svg
        width={width}
        height={chartHeight}
        className="block touch-none select-none"
        onPointerEnter={handleEnter}
        onPointerMove={handleMove}
        onPointerLeave={handleLeave}
        role="img"
        aria-label={`Chart of ${series.length} series`}
      >
        <defs>
          {series.map((_, i) => (
            <linearGradient
              key={i}
              id={`${gradientId}-${i}`}
              x1="0"
              x2="0"
              y1="0"
              y2="1"
            >
              <stop
                offset="0%"
                stopColor={seriesColor(i)}
                stopOpacity={areaOpacity}
              />
              <stop offset="100%" stopColor={seriesColor(i)} stopOpacity={0} />
            </linearGradient>
          ))}
        </defs>
        {yTicks.map((v, i) => (
          <g key={v}>
            <line
              x1={marginLeft}
              x2={width - marginRight}
              y1={y(v)}
              y2={y(v)}
              strokeDasharray={v === 0 ? undefined : '2 4'}
              className={
                v === 0 ? 'stroke-foreground/15' : 'stroke-foreground/8'
              }
              shapeRendering="crispEdges"
            />
            <text
              x={marginLeft - 8}
              y={y(v)}
              dy="0.32em"
              textAnchor="end"
              className="fill-text-muted text-xs tabular-nums"
            >
              {yLabels[i]}
            </text>
          </g>
        ))}
        {xTicks.map((ms) => (
          <text
            key={ms}
            x={x(ms)}
            y={chartHeight - 4}
            textAnchor="middle"
            className="fill-text-muted text-xs tabular-nums"
          >
            {formatClock(ms, withDate)}
          </text>
        ))}
        {paths.map((p, i) =>
          hidden.has(i) ? null : (
            <path key={`a${i}`} d={p.area} fill={`url(#${gradientId}-${i})`} />
          ),
        )}
        {paths.map((p, i) =>
          hidden.has(i) ? null : (
            <path
              key={`l${i}`}
              d={p.line}
              fill="none"
              stroke={seriesColor(i)}
              strokeWidth={1.75}
              strokeLinejoin="round"
              strokeLinecap="round"
            />
          ),
        )}
        {showHover ? (
          <g pointerEvents="none">
            <line
              x1={hoverX}
              x2={hoverX}
              y1={marginTop}
              y2={marginTop + plotHeight}
              className="stroke-foreground/35"
              shapeRendering="crispEdges"
            />
            {hovered.map((h) => (
              <circle
                key={h.index}
                cx={hoverX}
                cy={y(h.value)}
                r={3.5}
                fill={seriesColor(h.index)}
                className="stroke-background-primary"
                strokeWidth={2}
              />
            ))}
          </g>
        ) : null}
      </svg>
      {showHover && pointerInside && hovered.length > 0 ? (
        <div
          role="tooltip"
          className="bg-tooltip-bg border-foreground/10 pointer-events-none absolute top-1 left-(--tip-x) z-10 w-50 rounded-md border px-2.5 py-2 text-xs shadow-md"
          style={{ '--tip-x': `${Math.max(0, tooltipLeft)}px` }}
        >
          <div className="text-text-muted mb-1 tabular-nums">
            {formatClockSeconds(hoverMs, withDate)}
          </div>
          <ul className="space-y-0.5">
            {hovered.slice(0, tooltipRows).map((h) => (
              <li key={h.index} className="flex items-center gap-2">
                <span
                  className="size-2 shrink-0 rounded-full bg-(--series-color)"
                  style={{ '--series-color': seriesColor(h.index) }}
                  aria-hidden
                />
                <span className="text-text-secondary min-w-0 flex-1 truncate">
                  {names[h.index]}
                </span>
                <span className="text-foreground font-medium tabular-nums">
                  {formatValue(h.value, unit)}
                </span>
              </li>
            ))}
          </ul>
          {hovered.length > tooltipRows ? (
            <div className="text-text-muted mt-1">
              {hovered.length - tooltipRows} more in the legend
            </div>
          ) : null}
        </div>
      ) : null}
    </div>
  )
}
