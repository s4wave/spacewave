import { useCallback, useMemo, useState, type ReactNode } from 'react'
import {
  LuArrowDown,
  LuArrowUp,
  LuLoaderCircle,
  LuPencil,
  LuTrash2,
  LuTriangleAlert,
} from 'react-icons/lu'

import {
  PanelKind,
  PanelUnit,
  ResultType,
  type Panel,
  type QueryResponse,
  type Series,
} from '@s4wave/sdk/prom/prom.pb.js'
import { cn } from '@s4wave/web/style/utils.js'

import { PromChart } from './PromChart.js'
import {
  fillLevel,
  formatAgo,
  formatClock,
  formatValue,
  sampleAt,
  seriesColor,
  seriesLabels,
  targetName,
  type FillLevel,
} from './prom-view.js'

// PanelAnswer is the state of a panel's query.
export type PanelAnswer =
  // The first answer has not arrived.
  | { state: 'loading' }
  // The engine refused or failed the expression.
  | { state: 'error'; message: string }
  // The query answered over startMs to endMs. refreshing is set while a
  // newer answer is on its way. failure is the error of the latest run when
  // it failed after this answer, which stays drawn until a run succeeds.
  | {
      state: 'answered'
      resp: QueryResponse
      startMs: number
      endMs: number
      stepMs: number
      refreshing: boolean
      failure?: string
    }

// StaleTarget is a target a panel read whose Device stopped committing.
export interface StaleTarget {
  objectKey: string
  lastScrapeMs: number
}

// PanelActions are the writer's actions on a panel. A reader has none.
export interface PanelActions {
  onEdit: () => void
  onMoveUp?: () => void
  onMoveDown?: () => void
  onRemove: () => void
}

export interface PromPanelViewProps {
  panel: Panel
  answer: PanelAnswer
  // rangeLabel identifies the time range, such as 1h.
  rangeLabel: string
  stale: readonly StaleTarget[]
  nowMs: number
  // width is the panel body's width in pixels, zero until measured.
  width: number
  hoverMs: number | null
  onHover: (ms: number | null) => void
  onOpenTarget?: (objectKey: string) => void
  actions?: PanelActions
}

// PromPanelView shows one panel in the state of its query: a placeholder of
// the chart's height, a chart or values with a legend, no samples, or the
// engine's error, with notes for stale targets.
export function PromPanelView({
  panel,
  answer,
  rangeLabel,
  stale,
  nowMs,
  width,
  hoverMs,
  onHover,
  onOpenTarget,
  actions,
}: PromPanelViewProps) {
  const isValue = panel.kind === PanelKind.VALUE
  const series = useMemo(
    () => (answer.state === 'answered' ? (answer.resp.series ?? []) : []),
    [answer],
  )
  const labels = useMemo(() => seriesLabels(series), [series])
  const names = useMemo(() => labels.map((l) => l.join(' · ')), [labels])
  const [hidden, setHidden] = useState<ReadonlySet<string>>(new Set())
  const hiddenIndexes = useMemo(
    () => new Set(names.flatMap((n, i) => (hidden.has(n) ? [i] : []))),
    [names, hidden],
  )
  const toggle = useCallback((name: string) => {
    setHidden((prev) => {
      const next = new Set(prev)
      if (!next.delete(name)) next.add(name)
      return next
    })
  }, [])

  const answered = answer.state === 'answered' ? answer : null
  return (
    <section
      aria-label={panel.title}
      className="group/panel border-foreground/8 bg-background-card/40 flex h-full min-w-0 flex-col rounded-lg border"
    >
      <header className="flex h-10 shrink-0 items-center gap-2 pr-2 pl-4">
        <h3 className="text-foreground min-w-0 flex-1 truncate text-sm font-semibold">
          {panel.title}
        </h3>
        {answered?.failure ? (
          <span
            className="text-warning flex items-center"
            title={`The latest refresh failed: ${answered.failure}`}
          >
            <LuTriangleAlert className="size-3.5" aria-hidden />
            <span className="sr-only">
              The latest refresh failed: {answered.failure}
            </span>
          </span>
        ) : null}
        <RefreshIndicator active={answered?.refreshing ?? false} />
        {actions ? <PanelActionButtons actions={actions} /> : null}
      </header>

      <div className="flex min-w-0 flex-1 flex-col px-1 pb-3">
        {renderBody()}
      </div>

      {stale.length > 0 ? (
        <ul className="border-foreground/8 space-y-0.5 border-t px-4 py-2">
          {stale.map((t) => (
            <li
              key={t.objectKey}
              className="text-text-muted flex items-center gap-1.5 text-xs"
            >
              <LuTriangleAlert className="text-warning size-3" aria-hidden />
              <button
                type="button"
                className="hover:text-foreground underline-offset-2 hover:underline"
                onClick={() => onOpenTarget?.(t.objectKey)}
              >
                {targetName(t.objectKey)} last scraped{' '}
                {formatAgo(t.lastScrapeMs, nowMs)} ago.
              </button>
            </li>
          ))}
        </ul>
      ) : null}
    </section>
  )

  // renderBody renders the panel's body for the answer's state.
  function renderBody() {
    switch (answer.state) {
      case 'loading':
        return (
          <div className="bg-foreground/3 mx-2 h-40 animate-pulse rounded" />
        )
      case 'error':
        return (
          <PanelMessage>
            <p className="text-foreground">
              This expression did not run: {answer.message}
            </p>
            <code className="text-foreground-alt mt-1 block text-xs break-all">
              {panel.expr}
            </code>
          </PanelMessage>
        )
      case 'answered':
        if (
          answer.resp.resultType === ResultType.STRING ||
          series.length === 0
        ) {
          return (
            <PanelMessage>
              <p className="text-foreground">
                No samples for this expression in the last {rangeLabel}.
              </p>
              <code className="text-foreground-alt mt-1 block text-xs break-all">
                {panel.expr}
              </code>
            </PanelMessage>
          )
        }
        if (isValue) {
          return <ValueRows series={series} labels={labels} panel={panel} />
        }
        return (
          <div>
            {width > 0 ? (
              <PromChart
                series={series}
                names={names}
                hidden={hiddenIndexes}
                startMs={answer.startMs}
                endMs={answer.endMs}
                stepMs={answer.stepMs}
                unit={panel.unit ?? 0}
                width={width}
                hoverMs={hoverMs}
                onHover={onHover}
              />
            ) : (
              <div className="h-40" />
            )}
            <Legend
              series={series}
              names={names}
              hidden={hidden}
              onToggle={toggle}
              hoverMs={hoverMs}
              panel={panel}
            />
          </div>
        )
    }
  }
}

// PanelMessage holds a message in the chart's height.
function PanelMessage({ children }: { children: ReactNode }) {
  return (
    <div className="flex h-40 flex-col justify-center px-3 text-sm">
      {children}
    </div>
  )
}

// RefreshIndicator spins while a newer answer is on its way. It fades in
// only after a refresh has run for a moment, so the routine refresh on each
// scrape commit draws nothing, and a slow one, such as a new range, shows.
function RefreshIndicator({ active }: { active: boolean }) {
  return (
    <span
      className={cn(
        'text-text-muted flex items-center transition-opacity duration-200 ease-out',
        active ? 'opacity-100 delay-700' : 'opacity-0',
      )}
      aria-hidden={!active}
      title={active ? 'Refreshing' : undefined}
    >
      <LuLoaderCircle
        className={cn('size-3.5', active && 'motion-safe:animate-spin')}
      />
      {active ? <span className="sr-only">Refreshing</span> : null}
    </span>
  )
}

// PanelActionButtons are the writer's Move, Edit and Remove buttons. They
// stay faint until the pointer is over the panel or a button has focus, so
// the panel's data leads, and stay shown where there is no hover.
function PanelActionButtons({ actions }: { actions: PanelActions }) {
  const btn =
    'text-text-muted hover:text-foreground hover:bg-foreground/8 focus-visible:text-foreground focus-visible:outline-brand flex size-6 items-center justify-center rounded transition-colors duration-150 focus-visible:outline-1 disabled:pointer-events-none disabled:opacity-30'
  return (
    <div className="flex items-center opacity-0 transition-opacity duration-150 ease-out group-focus-within/panel:opacity-100 group-hover/panel:opacity-100 pointer-coarse:opacity-100">
      <button
        type="button"
        className={btn}
        title="Move up"
        aria-label="Move up"
        disabled={!actions.onMoveUp}
        onClick={actions.onMoveUp}
      >
        <LuArrowUp className="size-3.5" />
      </button>
      <button
        type="button"
        className={btn}
        title="Move down"
        aria-label="Move down"
        disabled={!actions.onMoveDown}
        onClick={actions.onMoveDown}
      >
        <LuArrowDown className="size-3.5" />
      </button>
      <button
        type="button"
        className={btn}
        title="Edit"
        aria-label="Edit"
        onClick={actions.onEdit}
      >
        <LuPencil className="size-3.5" />
      </button>
      <button
        type="button"
        className={cn(btn, 'hover:text-error focus-visible:text-error')}
        title="Remove"
        aria-label="Remove"
        onClick={actions.onRemove}
      >
        <LuTrash2 className="size-3.5" />
      </button>
    </div>
  )
}

// Legend lists each series with its color and its value at the hover time,
// or its latest value. Clicking a row hides or shows its line.
function Legend({
  series,
  names,
  hidden,
  onToggle,
  hoverMs,
  panel,
}: {
  series: readonly Series[]
  names: readonly string[]
  hidden: ReadonlySet<string>
  onToggle: (name: string) => void
  hoverMs: number | null
  panel: Panel
}) {
  return (
    <ul className="max-h-24 space-y-px overflow-y-auto px-2 pt-2">
      {series.map((s, i) => {
        const sample = sampleAt(s, hoverMs)
        const off = hidden.has(names[i])
        return (
          <li key={names[i]}>
            <button
              type="button"
              aria-pressed={!off}
              onClick={() => onToggle(names[i])}
              className={cn(
                'hover:bg-foreground/5 flex h-6 w-full items-center gap-2 rounded px-1.5 text-left text-xs transition-colors duration-150',
                off && 'opacity-40',
              )}
            >
              <span
                className="h-0.5 w-3 shrink-0 rounded-full bg-(--series-color)"
                style={{ '--series-color': seriesColor(i) }}
                aria-hidden
              />
              <span className="text-text-secondary min-w-0 flex-1 truncate">
                {names[i]}
              </span>
              <span className="text-foreground font-medium tabular-nums">
                {sample ? formatValue(sample.value ?? 0, panel.unit ?? 0) : ''}
              </span>
            </button>
          </li>
        )
      })}
    </ul>
  )
}

// fillClass colors a gauge's fill by its level.
const fillClass: Record<FillLevel, string> = {
  normal: 'bg-foreground/45',
  warn: 'bg-warning',
  critical: 'bg-error',
}

// ValueRows shows one value per series: its name, its value and, for a
// percentage, a gauge colored by how full it reads. Rows share one grid, so
// names, gauges and values line up down the list. Hovering a row shows the
// sample's time.
function ValueRows({
  series,
  labels,
  panel,
}: {
  series: readonly Series[]
  labels: readonly string[][]
  panel: Panel
}) {
  const unit = panel.unit ?? 0
  const gauge = unit === PanelUnit.PERCENT
  return (
    <ul className="flex min-h-40 flex-col justify-center px-3">
      {series.map((s, i) => {
        const sample = sampleAt(s, null)
        const value = sample?.value
        const [lead, ...rest] = labels[i]
        return (
          <li
            key={labels[i].join(' · ')}
            title={sample ? formatClock(Number(sample.timeMs ?? 0n)) : ''}
            className="flex h-8 items-center gap-4"
          >
            <span className="min-w-0 flex-1 truncate text-sm">
              <span className="text-foreground">{lead}</span>
              {rest.length > 0 ? (
                <span className="text-text-muted"> · {rest.join(' · ')}</span>
              ) : null}
            </span>
            {gauge ? <Gauge percent={value} /> : null}
            <span
              className={cn(
                'text-foreground shrink-0 text-right text-sm font-semibold tabular-nums',
                gauge && 'w-16',
              )}
            >
              {value !== undefined ? formatValue(value, unit) : ''}
            </span>
          </li>
        )
      })}
    </ul>
  )
}

// Gauge draws a percentage as a bar filled to it, colored by its level. The
// value beside it carries the number, so the bar is hidden from assistive
// technology.
function Gauge({ percent }: { percent: number | undefined }) {
  const valid = percent !== undefined && Number.isFinite(percent)
  const clamped = valid ? Math.min(Math.max(percent, 0), 100) : 0
  return (
    <div
      aria-hidden
      className="bg-foreground/8 h-1.5 w-2/5 max-w-64 min-w-16 shrink-0 overflow-hidden rounded-full"
    >
      {valid ? (
        <div
          className={cn(
            'h-full w-(--gauge-fill) rounded-full',
            fillClass[fillLevel(percent)],
          )}
          style={{ '--gauge-fill': `${clamped}%` }}
        />
      ) : null}
    </div>
  )
}
