import type { ReactNode } from 'react'
import {
  LuBan,
  LuCircleCheck,
  LuCircleDot,
  LuCirclePause,
  LuCircleHelp,
  LuPlay,
  LuX,
} from 'react-icons/lu'

import { ViewerRailGlyph } from '@s4wave/web/object/ViewerSide.js'
import { cn } from '@s4wave/web/style/utils.js'
import type {
  FlowgraphRunList,
  FlowgraphRunSummary,
} from '@s4wave/sdk/flowgraph/flowgraph.pb.js'

import {
  runActions,
  runName,
  runStatus,
  runTiming,
  runWhen,
  type RunTone,
} from './flowgraphRuns.js'

// TONE_CLASS colors a state glyph by tone.
const TONE_CLASS: Record<RunTone, string> = {
  live: 'text-brand',
  warn: 'text-warning',
  ok: 'text-success',
  muted: 'text-muted-foreground',
}

// RunGlyph is a run state's glyph. Each tone has its own shape, so the state
// reads without color.
function RunGlyph({
  tone,
  label,
  className,
}: {
  tone: RunTone
  label: string
  className?: string
}) {
  const Glyph =
    tone === 'live'
      ? LuCircleDot
      : tone === 'warn'
        ? LuCirclePause
        : tone === 'ok'
          ? LuCircleCheck
          : label === 'Cancelled'
            ? LuBan
            : LuCircleHelp
  return (
    <Glyph
      aria-hidden
      className={cn('size-3.5 shrink-0', TONE_CLASS[tone], className)}
    />
  )
}

// FlowgraphRunRowsProps configures FlowgraphRunRows.
export interface FlowgraphRunRowsProps {
  // list is the graph's newest runs, or null before the first read.
  list: FlowgraphRunList | null
  // error is the run watch's failure.
  error: string | null
  retry: () => void
  // shownKey is the run the canvas shows.
  shownKey: string | null
  onPress: (runKey: string) => void
}

/**
 * FlowgraphRunRows lists the graph's runs, newest first, in the side column
 * and the narrow Details popover. Each row is a press that shows the run on
 * the canvas; pressing the shown run hides it.
 */
export function FlowgraphRunRows({
  list,
  error,
  retry,
  shownKey,
  onPress,
}: FlowgraphRunRowsProps) {
  if (!list) {
    return error ? (
      <RunListNote>
        <span>Could not read runs: {error}</span>
        <button
          type="button"
          onClick={retry}
          className="focus-ring text-foreground-alt hover:text-link-hover w-fit rounded-sm underline underline-offset-2"
        >
          Retry
        </button>
      </RunListNote>
    ) : (
      <RunListNote>Loading runs</RunListNote>
    )
  }
  const runs = list.runs ?? []
  if (runs.length === 0) {
    return (
      <RunListNote>
        <span>No runs yet. Start one from a terminal:</span>
        <code className="text-foreground-alt font-mono break-all">
          spacewave flowgraph run start &lt;run-key&gt;
        </code>
      </RunListNote>
    )
  }
  const total = list.total ?? runs.length
  return (
    <>
      <ul aria-label="Runs, newest first" className="flex flex-col">
        {runs.map((run) => (
          <RunRow
            key={run.runKey}
            run={run}
            shown={run.runKey === shownKey}
            onPress={onPress}
          />
        ))}
      </ul>
      {total > runs.length ? (
        <RunListNote>
          Showing the newest {runs.length} of {total} runs.
        </RunListNote>
      ) : null}
      {error ? (
        <RunListNote>
          <span>Run updates stopped: {error}</span>
        </RunListNote>
      ) : null}
    </>
  )
}

// RunListNote is a muted line under or instead of the run rows.
function RunListNote({ children }: { children: ReactNode }) {
  return (
    <p className="text-muted-foreground flex flex-col gap-1 py-1.5 pe-2 text-xs">
      {children}
    </p>
  )
}

// RunRow is one run: its state glyph, name and start. The row is a toggle.
function RunRow({
  run,
  shown,
  onPress,
}: {
  run: FlowgraphRunSummary
  shown: boolean
  onPress: (runKey: string) => void
}) {
  const key = run.runKey ?? ''
  const status = runStatus(run)
  return (
    <li>
      <button
        type="button"
        aria-pressed={shown}
        aria-label={`${runName(key)}, ${status.label}, ${runTiming(run)}`}
        title={`${key}\n${status.label}. ${runTiming(run)}`}
        onClick={() => onPress(key)}
        className={cn(
          'focus-ring h-viewer-row flex w-full items-center gap-2 rounded pe-1 text-start text-xs transition-colors',
          shown
            ? 'bg-foreground/8 text-foreground'
            : 'text-foreground-alt hover:bg-foreground/5 hover:text-foreground',
        )}
      >
        <RunGlyph tone={status.tone} label={status.label} />
        <span className="min-w-0 flex-1 truncate font-mono">
          {runName(key)}
        </span>
        <span className="text-muted-foreground shrink-0 tabular-nums">
          {runWhen(run)}
        </span>
      </button>
    </li>
  )
}

/** FlowgraphRunRail is the collapsed column's glyph for the newest run. */
export function FlowgraphRunRail({ list }: { list: FlowgraphRunList | null }) {
  const latest = list?.runs?.[0]
  if (!latest) return null
  const status = runStatus(latest)
  return (
    <ViewerRailGlyph
      label={`Last run: ${status.label}`}
      icon={
        <RunGlyph tone={status.tone} label={status.label} className="size-4" />
      }
    />
  )
}

// FlowgraphRunStripProps configures FlowgraphRunStrip.
export interface FlowgraphRunStripProps {
  runKey: string
  // summary is the shown run's row, or null while it loads.
  summary: FlowgraphRunSummary | null
  // error is the run watch's failure.
  error: string | null
  retry: () => void
  // revision is the graph's current revision.
  revision: bigint
  busy: boolean
  onCancel: (runKey: string) => void
  onResume: (runKey: string) => void
  onHide: () => void
}

/**
 * FlowgraphRunStrip heads the canvas while it shows a run: the run's name,
 * state and timing, why it paused, and the controls the backend accepts for
 * it. Hide run returns the canvas to the plain graph.
 */
export function FlowgraphRunStrip({
  runKey,
  summary,
  error,
  retry,
  revision,
  busy,
  onCancel,
  onResume,
  onHide,
}: FlowgraphRunStripProps) {
  const status = summary ? runStatus(summary) : null
  const actions = summary
    ? runActions(summary, revision)
    : { cancel: false, resume: false, move: false }
  const detail = stripDetail(summary, error, revision)
  const reason = summary?.pauseReason

  return (
    <div
      role="region"
      aria-label={`Run ${runName(runKey)}`}
      className="border-foreground/8 viewer-inset-x flex shrink-0 flex-col border-b py-1"
    >
      <div className="flex min-h-7 items-center gap-2 text-xs">
        {status ? (
          <RunGlyph
            tone={status.tone}
            label={status.label}
            className="size-4"
          />
        ) : null}
        <span className="text-foreground min-w-0 shrink truncate font-mono font-medium">
          {runName(runKey)}
        </span>
        {status ? (
          <span className={cn('shrink-0 font-medium', TONE_CLASS[status.tone])}>
            {status.label}
          </span>
        ) : null}
        <span className="text-muted-foreground min-w-0 flex-1 truncate">
          {detail}
        </span>
        {error ? <StripPress onClick={retry}>Retry</StripPress> : null}
        {actions.resume ? (
          <StripPress disabled={busy} onClick={() => onResume(runKey)}>
            <LuPlay aria-hidden className="size-3" />
            Resume
          </StripPress>
        ) : null}
        {actions.move ? (
          <StripPress disabled={busy} onClick={() => onResume(runKey)}>
            Move to rev {revision.toString()}
          </StripPress>
        ) : null}
        {actions.cancel ? (
          <StripPress disabled={busy} onClick={() => onCancel(runKey)}>
            Cancel run
          </StripPress>
        ) : null}
        <button
          type="button"
          aria-label="Hide run"
          title="Hide run"
          onClick={onHide}
          className="focus-ring text-foreground-alt hover:bg-foreground/8 hover:text-foreground flex size-6 shrink-0 items-center justify-center rounded transition-colors pointer-coarse:size-11"
        >
          <LuX aria-hidden className="size-3.5" />
        </button>
      </div>
      {reason ? (
        <p className="text-warning ps-6 pb-0.5 text-xs">Paused: {reason}</p>
      ) : null}
    </div>
  )
}

// stripDetail is the strip's timing line: the read error, the run's timing
// and the revision it ran when the graph has moved on, or a loading note.
function stripDetail(
  summary: FlowgraphRunSummary | null,
  error: string | null,
  revision: bigint,
): string {
  if (error) return `Could not read the run: ${error}`
  if (!summary) return 'Loading the run'
  const ran = summary.flowgraphRevision ?? 0n
  const parts = [runTiming(summary)]
  if (ran && ran !== revision) {
    parts.push(
      `Ran rev ${ran.toString()}, graph is now at rev ${revision.toString()}`,
    )
  }
  return parts.join('. ')
}

// StripPress is a compact bordered press in the run strip.
function StripPress({
  children,
  disabled,
  onClick,
}: {
  children: ReactNode
  disabled?: boolean
  onClick: () => void
}) {
  return (
    <button
      type="button"
      disabled={disabled}
      onClick={onClick}
      className="focus-ring border-foreground/12 text-foreground-alt hover:bg-foreground/6 hover:text-foreground flex h-6 shrink-0 items-center gap-1 rounded border px-2 font-medium transition-colors disabled:opacity-50 pointer-coarse:h-11"
    >
      {children}
    </button>
  )
}
