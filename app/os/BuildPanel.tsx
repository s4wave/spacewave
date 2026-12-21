import { useState, type ReactNode } from 'react'
import {
  LuCircleAlert,
  LuCircleCheck,
  LuCircleSlash,
  LuCopy,
  LuFolderOpen,
  LuHammer,
  LuListTree,
  LuLoaderCircle,
  LuPlay,
  LuRefreshCw,
  LuScrollText,
  LuUnplug,
} from 'react-icons/lu'

import {
  BuildMode,
  PreviewAction,
  type ArtifactTreeManifest,
  type BuildPreview,
  type BuildRunSnapshot,
  type BuildTaskSnapshot,
} from '@go/github.com/s4wave/spacewave/os/build/service/service.pb.js'
import { FactList, FactRow } from '@s4wave/web/ui/FactList.js'
import { cn } from '@s4wave/web/style/utils.js'

import {
  bytesText,
  durationText,
  phaseLabel,
  reasonLabel,
  type ArtifactFiles,
  type BuildPhase,
  type BuildPress,
  type BuildRunModel,
  type Promotion,
  type RunArtifact,
  promoteFailure,
  promoteGranted,
  ungrantedText,
  progressText,
  runEnded,
  stepCounts,
  taskState,
} from './build-run.js'
import { fieldClass, pressClass } from './setup-styles.js'
import { StepLog } from './StepLog.js'
import type { TaskLogSource } from './step-log.js'

/** BuildPanelProps draws one OS Config's build run and its presses. */
export interface BuildPanelProps {
  model: BuildRunModel
  phase: BuildPhase
  savedRevision: bigint
  // presses lists the presses that work now; block says why Plan is missing.
  presses: Set<BuildPress>
  block?: string
  writer: boolean
  // host names the OS host a plan builds on, empty while none is linked.
  // hostKey is its Device key: a run on that Device shows the host's name,
  // and a run on another Device never borrows it.
  host: string
  hostKey?: string
  // logs streams a step's live log; unset, steps show only their snapshot.
  logs?: TaskLogSource
  mode: BuildMode
  // artifacts lists the output trees a person can inspect and copy, the
  // primary tree first; target is where the tree shown copies to.
  artifacts: RunArtifact[]
  target?: string
  onMode: (mode: BuildMode) => void
  onPlan: () => void
  onStart: () => void
  onCancel: () => void
  onArtifact: (artifact: string) => void
  onFiles: () => void
  onPromote: () => void
  onOpen: (key: string) => void
  // onReconnect reopens a watch that stopped reconnecting, set only then.
  onReconnect?: () => void
}

/**
 * BuildPanel plans a build of the saved OS Config on its OS host,
 * previews what it reuses and builds, starts it, follows it to its outcome
 * and offers the verified images. Every state the build service reports has
 * its own statement; Succeeded shows only with verified outputs.
 */
export function BuildPanel(p: BuildPanelProps) {
  const run = p.model.run
  // A writer plans first; once a run shows, the run leads and planning
  // again sits below it, hidden while the run is busy and Plan is not
  // offered.
  const planFirst = p.writer && !run
  const planAfter = p.writer && !!run && p.presses.has('plan')
  const blockLine = p.block && <p className="text-foreground-alt">{p.block}</p>
  return (
    <div className="flex flex-col gap-5 text-xs">
      {planFirst && <PlanForm {...p} />}
      {!run && blockLine}
      {p.model.problem && (
        <Line tone="bad" icon={<LuCircleAlert />} alert>
          {p.model.problem}
        </Line>
      )}
      {p.model.watchLost && <WatchLost {...p} message={p.model.watchLost} />}
      {run && <RunSection {...p} run={run} />}
      {run && blockLine}
      {planAfter && <PlanForm {...p} />}
      {!run && p.phase === 'none' && !p.block && (
        <p className="text-foreground-alt">
          No build of this OS Config yet. Plan one to see what it builds.
        </p>
      )}
    </div>
  )
}

// PlanForm names the host, chooses the mode and plans a build.
function PlanForm(p: BuildPanelProps) {
  const planned = !!p.model.run
  return (
    <section aria-label="Plan a build" className="flex flex-col gap-2">
      <h3 className="text-foreground-alt font-medium">Plan a build</h3>
      <div className="flex flex-wrap items-end gap-3">
        <HostField host={p.host} />
        <label className="flex flex-col gap-1">
          <span className="text-foreground-alt">Mode</span>
          <select
            aria-label="Build mode"
            value={String(p.mode)}
            onChange={(e) => p.onMode(Number(e.target.value) as BuildMode)}
            className={fieldClass}
          >
            <option value={String(BuildMode.GRAPH)}>Per package</option>
            <option value={String(BuildMode.WHOLE)}>Whole image</option>
          </select>
        </label>
        {p.presses.has('plan') && (
          <button type="button" onClick={p.onPlan} className={pressClass}>
            <LuHammer aria-hidden />
            {planned ? 'Plan again' : 'Plan build'}
          </button>
        )}
      </div>
      <p className="text-foreground-alt/70 max-w-prose">
        Per package previews which packages the build reuses and why the others
        rebuild. A plan builds saved revision {String(p.savedRevision)}.
      </p>
    </section>
  )
}

// HostField names the OS host a plan builds on; the picker above the views
// chooses it, so a plan never names a Device the editor is not linked to.
function HostField({ host }: { host: string }) {
  return (
    <div className="flex min-w-0 flex-col gap-1">
      <span className="text-foreground-alt">Builds on</span>
      <span className="h-viewer-press flex max-w-64 min-w-0 items-center">
        <span className="truncate">{host || 'No OS host'}</span>
      </span>
    </div>
  )
}

type Tone = 'busy' | 'warn' | 'bad' | 'good' | 'muted'

const toneClass: Record<Tone, string> = {
  busy: 'text-foreground-alt',
  warn: 'text-warning',
  bad: 'text-destructive',
  good: 'text-success',
  muted: 'text-foreground-alt',
}

// WatchLost states a lost watch: whether it reconnects on its own, and
// that a live run keeps going on its Device meanwhile.
function WatchLost(p: BuildPanelProps & { message: string }) {
  const live = p.phase === 'running' || p.phase === 'verifying'
  const next = p.onReconnect ? '' : ' Reconnecting.'
  return (
    <div className="flex flex-wrap items-center gap-2">
      <Line tone="warn" icon={<LuUnplug />}>
        Lost the build's watch: {p.message}.{next}
        {live ? ' The build keeps running on its Device.' : ''}
      </Line>
      {p.onReconnect && (
        <button type="button" onClick={p.onReconnect} className={pressClass}>
          <LuRefreshCw aria-hidden />
          Reconnect
        </button>
      )}
    </div>
  )
}

// Line is one statement with its icon.
function Line(props: {
  tone: Tone
  icon: ReactNode
  alert?: boolean
  children: ReactNode
}) {
  return (
    <p
      role={props.alert ? 'alert' : 'status'}
      className={cn('flex items-baseline gap-2', toneClass[props.tone])}
    >
      <span aria-hidden className="flex shrink-0 self-center [&_svg]:size-3.5">
        {props.icon}
      </span>
      <span className="min-w-0">{props.children}</span>
    </p>
  )
}

const spinner = <LuLoaderCircle className="motion-safe:animate-spin" />

// RunSection shows the run with progressive disclosure: its phase, where it
// builds and how far along it is, its presses and the steps that need eyes
// now; the plan, every step and the run's IDs fold below.
function RunSection(p: BuildPanelProps & { run: BuildRunSnapshot }) {
  const { run } = p
  const tasks = run.tasks ?? []
  // A step log needs the run's ID; the record of an unplanned run has none.
  const ended = runEnded(run)
  const steps: StepsProps = {
    tasks,
    ended,
    logs: run.runId ? p.logs : undefined,
    step: { runId: run.runId ?? '', childSpaceId: run.childSpaceId ?? '' },
  }
  return (
    <section aria-label="Build run" className="flex flex-col gap-3">
      <h3 className="text-foreground-alt font-medium">{phaseLabel[p.phase]}</h3>
      <PhaseLine
        phase={p.phase}
        run={run}
        saved={p.savedRevision}
        host={runHost(p.host, p.hostKey, run.deviceKey)}
      />
      {tasks.length > 0 && <Progress tasks={tasks} run={run} ended={ended} />}
      <RunPresses {...p} />
      {p.phase === 'succeeded' && <Outputs {...p} run={run} />}
      <NowSteps {...steps} />
      {run.preview && (
        <PlanPreview
          preview={run.preview}
          open={p.phase === 'planned' || p.phase === 'outdated'}
        />
      )}
      {tasks.length > 0 && (
        <Fold summary={`All steps (${tasks.length})`}>
          <StepList {...steps} />
        </Fold>
      )}
      <RunDetails run={run} />
    </section>
  )
}

// RunPresses starts or cancels the run when the service allows it.
function RunPresses(p: BuildPanelProps) {
  if (!p.presses.has('start') && !p.presses.has('cancel')) return null
  return (
    <div className="flex flex-wrap gap-2">
      {p.presses.has('start') && (
        <button type="button" onClick={p.onStart} className={pressClass}>
          <LuPlay aria-hidden />
          Start build
        </button>
      )}
      {p.presses.has('cancel') && (
        <button type="button" onClick={p.onCancel} className={pressClass}>
          <LuCircleSlash aria-hidden />
          Cancel build
        </button>
      )}
    </div>
  )
}

// StepsProps are a run's steps and how to follow their logs.
interface StepsProps {
  tasks: BuildTaskSnapshot[]
  // ended is a run that stopped; a step it left Running runs no more.
  ended: boolean
  logs?: TaskLogSource
  step: { runId: string; childSpaceId: string }
}

// NowSteps lifts the running and failed steps, the ones a person watches,
// above the folded list of every step.
function NowSteps(p: StepsProps) {
  const now = p.tasks.filter((t) => {
    const s = taskState(t)
    return s === 'Failed' || (s === 'Running' && !p.ended)
  })
  if (!now.length) return null
  const running = now.some((t) => taskState(t) === 'Running')
  return (
    <section aria-label="Steps now" className="flex flex-col gap-1">
      <h4 className="text-foreground-alt font-medium">
        {running ? 'Building now' : 'Failed steps'}
      </h4>
      <StepList {...p} tasks={now} />
    </section>
  )
}

// PlanPreview shows the plan open while it waits to start, else folded.
function PlanPreview(props: { preview: BuildPreview; open: boolean }) {
  if (props.open) return <Preview preview={props.preview} />
  return (
    <Fold summary={previewSummary(props.preview)}>
      <Preview preview={props.preview} />
    </Fold>
  )
}

// RunDetails folds the run's IDs and digests, for support and the CLI.
function RunDetails({ run }: { run: BuildRunSnapshot }) {
  return (
    <Fold summary="Run details">
      <FactList dense>
        <FactRow
          label="Saved revision"
          value={String(run.workspaceRevision ?? 0n)}
          kind="text"
          control={null}
        />
        <FactRow label="Run" value={run.runId ?? ''} />
        <FactRow label="Device" value={run.deviceKey ?? ''} />
        <FactRow label="Worker" value={run.workerKey ?? ''} />
        <FactRow label="Plan" value={run.planDigest ?? ''} />
        <FactRow label="Inputs" value={run.inputDigest ?? ''} />
        <FactRow label="Job" value={run.jobKey ?? ''} />
        {run.downloadsCacheKey && (
          <FactRow label="Downloads cache" value={run.downloadsCacheKey} />
        )}
      </FactList>
    </Fold>
  )
}

// runHost names where a run builds: the OS host's name when the run is on
// it, never a raw Device key. hostKey unset trusts host as the run's.
function runHost(host: string, hostKey: string | undefined, device?: string) {
  if (!device) return host || 'the chosen Device'
  if (hostKey === undefined || hostKey === device) return host || 'its Device'
  return 'another Device'
}

// Fold is a closed section a person opens for more.
function Fold(props: { summary: string; children: ReactNode }) {
  return (
    <details className="flex flex-col gap-1">
      <summary className="text-foreground-alt focus-ring min-h-viewer-press cursor-pointer content-center rounded font-medium">
        {props.summary}
      </summary>
      <div className="flex flex-col gap-2 pt-1">{props.children}</div>
    </details>
  )
}

// count words n of a noun with its plural.
function count(n: number, noun: string): string {
  return `${n} ${noun}${n === 1 ? '' : 's'}`
}

// previewSummary is a folded plan's one line.
function previewSummary(preview: BuildPreview): string {
  return `Plan: builds ${count(preview.buildCount ?? 0, 'package')}, reuses ${preview.reuseCount ?? 0}`
}

// Progress shows how far along the run is from its steps, and when the
// build service last reported. The run carries no start time, so it
// shows no elapsed time rather than a guess.
function Progress(props: {
  tasks: BuildTaskSnapshot[]
  run: BuildRunSnapshot
  ended: boolean
}) {
  const counted = stepCounts(props.tasks)
  const c = props.ended ? { ...counted, running: 0 } : counted
  const pct = c.total ? Math.round((c.done / c.total) * 100) : 0
  const at = props.run.updatedAt
  return (
    <div className="flex flex-col gap-1">
      <div
        role="progressbar"
        aria-label="Build steps done"
        aria-valuemin={0}
        aria-valuemax={c.total}
        aria-valuenow={c.done}
        aria-valuetext={progressText(c)}
        className="bg-foreground/8 h-1.5 w-full max-w-md overflow-hidden rounded-full"
      >
        <div
          className={cn(
            'browser-progress-width h-full rounded-full',
            c.failed ? 'bg-destructive' : 'bg-brand',
          )}
          style={{ '--browser-progress-width': `${pct}%` }}
        />
      </div>
      <p className="text-foreground-alt tabular-nums">
        {progressText(c)}.{at && ` Last update ${at.toLocaleTimeString()}.`}
      </p>
    </div>
  )
}

// PhaseText words one phase from the run and the saved revision.
type PhaseText = {
  tone: Tone
  icon: ReactNode
  alert?: boolean
  text: (run: BuildRunSnapshot, saved: bigint, host: string) => ReactNode
}

type Outcome = NonNullable<BuildRunSnapshot['outcome']>

// outcomeOf reads the run's outcome when it is of one case.
function outcomeOf<C extends Outcome['case']>(run: BuildRunSnapshot, c: C) {
  const o = run.outcome
  return o?.case === c
    ? (o.value as Extract<Outcome, { case: C }>['value'])
    : undefined
}

// reasonText is the outcome's reason, else the run's, else the fallback.
function reasonText(
  reason: string | undefined,
  run: BuildRunSnapshot,
  or: string,
) {
  return reason || run.failureReason || or
}

// busy words a phase that waits on the build service.
const busy = (text: PhaseText['text']): PhaseText => ({
  tone: 'busy',
  icon: spinner,
  text,
})

// phaseText words every phase but failed, which FailedLine shows with its log.
const phaseText: Record<Exclude<BuildPhase, 'failed'>, PhaseText> = {
  none: busy(() => 'Reading the build from the build service.'),
  connecting: busy(() => 'Reading the build from the build service.'),
  unreachable: {
    tone: 'warn',
    icon: <LuUnplug />,
    text: () => 'The build service does not answer for this build.',
  },
  planning: busy(
    (_r, saved) => `Planning a build of saved revision ${String(saved)}.`,
  ),
  planned: {
    tone: 'muted',
    icon: <LuListTree />,
    text: () => 'Planned. Review what it builds, then start it.',
  },
  outdated: {
    tone: 'warn',
    icon: <LuCircleAlert />,
    text: (run, saved) =>
      `This plan builds saved revision ${String(run.workspaceRevision ?? 0n)}, but the OS Config is now at revision ${String(saved)}. Plan again to build it.`,
  },
  starting: busy(() => 'Starting the build.'),
  running: busy((_r, _s, host) => `Building on ${host}.`),
  verifying: busy(
    () => 'Built. Verifying every output file before it counts as done.',
  ),
  canceling: busy(() => 'Canceling the build.'),
  succeeded: {
    tone: 'good',
    icon: <LuCircleCheck />,
    text: (run) => {
      const n = outcomeOf(run, 'succeeded')?.verifiedArtifactCount
      if (!n) return 'Built and verified.'
      return `Built and verified ${n} output ${n === 1 ? 'tree' : 'trees'}.`
    },
  },
  canceled: {
    tone: 'muted',
    icon: <LuCircleSlash />,
    text: (run) => {
      const why = reasonText(outcomeOf(run, 'canceled')?.reason, run, '')
      return cancelText(why)
    },
  },
  accessDenied: {
    tone: 'bad',
    icon: <LuCircleAlert />,
    alert: true,
    text: (run) => {
      const o = outcomeOf(run, 'accessDenied')
      const who = o?.deniedSubject ? ` for ${o.deniedSubject}` : ''
      return `The build was refused${who}: ${reasonText(o?.reason, run, 'no reason given')}. Approve the Device for sandboxed builds, or choose another.`
    },
  },
  workerLost: {
    tone: 'bad',
    icon: <LuUnplug />,
    alert: true,
    text: (run, _s, host) => {
      const o = outcomeOf(run, 'workerLost')
      const where =
        !o?.deviceKey || o.deviceKey === run.deviceKey ? host : 'another Device'
      return `Lost the Worker on ${where}: ${reasonText(o?.reason, run, 'it stopped answering')}. Plan again once the Device is back.`
    },
  },
  stale: {
    tone: 'warn',
    icon: <LuCircleAlert />,
    alert: true,
    text: (run) => {
      const o = outcomeOf(run, 'stale')
      const revs = o
        ? ` (planned revision ${String(o.plannedRevision ?? 0n)}, now ${String(o.currentRevision ?? 0n)})`
        : ''
      return `The OS Config changed after planning${revs}, so the build did not start. Plan again.`
    },
  },
}

// cancelText states a cancel once: a bare cancel reads "Canceled.", and a
// reason that already leads with the word is not prefixed again.
function cancelText(reason: string): string {
  const why = reason.trim().replace(/[.!]+$/, '')
  const r = why.toLowerCase()
  if (
    !r ||
    /^(context |run |build run )?cancell?ed( by (the )?(user|person|request))?$/.test(
      r,
    )
  ) {
    return 'Canceled.'
  }
  return r.startsWith('cancel') ? `${why}.` : `Canceled: ${why}.`
}

// PhaseLine states the run's phase with the service's evidence for it.
function PhaseLine(props: {
  phase: BuildPhase
  run: BuildRunSnapshot
  saved: bigint
  host: string
}) {
  if (props.phase === 'failed') return <FailedLine run={props.run} />
  const t = phaseText[props.phase]
  return (
    <Line tone={t.tone} icon={t.icon} alert={t.alert}>
      {t.text(props.run, props.saved, props.host)}
    </Line>
  )
}

// FailedLine states a failed build, its failing step and the log tail.
function FailedLine({ run }: { run: BuildRunSnapshot }) {
  const o = run.outcome?.case === 'failed' ? run.outcome.value : undefined
  const tail = o?.logTail ?? []
  return (
    <div role="alert" className="flex flex-col gap-1">
      <Line tone="bad" icon={<LuCircleAlert />}>
        Failed
        {o?.failedTaskName ? ` in ${o.failedTaskName}` : ''}:{' '}
        {o?.reason || run.failureReason || 'no reason given'}
      </Line>
      {tail.length > 0 && (
        <pre
          aria-label="Log tail"
          className="bg-background-dark/40 max-h-60 overflow-auto rounded p-2 font-mono text-xs whitespace-pre-wrap"
        >
          {tail.join('\n')}
        </pre>
      )}
    </div>
  )
}

// Outputs lists the verified output trees, and the files and promotion of
// the tree shown.
function Outputs(p: BuildPanelProps & { run: BuildRunSnapshot }) {
  const trees = p.run.artifacts ?? []
  const shown =
    p.artifacts.find((a) => a.artifact === p.model.artifact) ?? p.artifacts[0]
  const noun = shown?.noun ?? 'images'
  return (
    <section aria-label="Outputs" className="flex flex-col gap-2">
      <h4 className="text-foreground-alt font-medium">Verified outputs</h4>
      <ul className="flex flex-col">
        {trees.map((t) => (
          <TreeRow key={t.name} tree={t} />
        ))}
      </ul>
      {p.artifacts.length > 1 && (
        <OutputChoice
          artifacts={p.artifacts}
          value={p.model.artifact}
          disabled={p.model.promotion.kind === 'promoting'}
          onChange={p.onArtifact}
        />
      )}
      <div className="flex flex-wrap gap-2">
        {p.presses.has('files') && (
          <button type="button" onClick={p.onFiles} className={pressClass}>
            <LuListTree aria-hidden />
            {p.model.files.kind === 'read' ? 'Check files again' : 'Show files'}
          </button>
        )}
        {p.presses.has('promote') && (
          <button type="button" onClick={p.onPromote} className={pressClass}>
            <LuCopy aria-hidden />
            Copy {noun} to this Space
          </button>
        )}
      </div>
      {p.writer &&
        p.model.promotion.kind === 'none' &&
        p.target &&
        !promoteGranted(p.run, p.target) && (
          <p className="text-foreground-alt max-w-prose text-sm">
            {ungrantedText(noun)}
          </p>
        )}
      <PromotionLine
        promotion={p.model.promotion}
        noun={noun}
        onOpen={p.onOpen}
      />
      <FilesList files={p.model.files} />
    </section>
  )
}

// TreeRow summarizes one verified output tree.
function TreeRow({ tree }: { tree: ArtifactTreeManifest }) {
  return (
    <li className="flex flex-wrap items-baseline gap-x-3 py-1">
      <span className="font-mono">{tree.name}</span>
      <span className="text-foreground-alt tabular-nums">
        {tree.entryCount ?? 0} files, {bytesText(tree.totalBytes)}
      </span>
      <span className="text-foreground-alt/70 min-w-0 truncate font-mono">
        {tree.digest}
      </span>
    </li>
  )
}

// StepDetails folds a step's inputs and outputs, and its snapshot log lines
// when no live log is offered.
function StepDetails(props: { task: BuildTaskSnapshot; withLog: boolean }) {
  const t = props.task
  const inputs = t.inputs ?? []
  const outputs = t.outputs ?? []
  const logs = props.withLog ? (t.logs ?? []) : []
  if (!inputs.length && !outputs.length && !logs.length) return null
  const parts = [`${inputs.length} inputs`, `${outputs.length} outputs`]
  if (logs.length) parts.push(`${logs.length} log lines`)
  return (
    <details className="flex flex-col gap-1">
      <summary className="text-foreground-alt focus-ring cursor-pointer rounded">
        Details ({parts.join(', ')})
      </summary>
      <div className="flex flex-col gap-2 pt-1 pl-3">
        {inputs.length > 0 && (
          <FactList dense>
            {inputs.map((inp) => (
              <FactRow
                key={`in-${inp.name}`}
                label={`Input: ${inp.name}`}
                value={inp.rootRef || inp.sourceTaskKey || ''}
              />
            ))}
          </FactList>
        )}
        {outputs.length > 0 && (
          <FactList dense>
            {outputs.map((out) => (
              <FactRow
                key={`out-${out.name}`}
                label={`Output: ${out.name}`}
                value={out.rootRef ?? ''}
              />
            ))}
          </FactList>
        )}
        {logs.length > 0 && (
          <pre className="bg-background-secondary text-metadata max-h-60 overflow-auto rounded p-2 font-mono whitespace-pre-wrap">
            {logs.slice(-200).join('\n')}
          </pre>
        )}
      </div>
    </details>
  )
}

// OutputChoice picks the output tree shown: the images or a system source
// output. It is held while a copy is in flight.
function OutputChoice(props: {
  artifacts: RunArtifact[]
  value: string
  disabled: boolean
  onChange: (artifact: string) => void
}) {
  return (
    <label className="flex flex-col gap-1">
      <span className="text-foreground-alt">Output</span>
      <select
        aria-label="Output"
        value={props.value}
        disabled={props.disabled}
        onChange={(e) => props.onChange(e.target.value)}
        className={cn(fieldClass, 'max-w-full self-start')}
      >
        {props.artifacts.map((a) => (
          <option key={a.name} value={a.artifact}>
            {a.label}
          </option>
        ))}
      </select>
    </label>
  )
}

// PromotionLine states the copy of the tree shown into this Space.
function PromotionLine(props: {
  promotion: Promotion
  noun: string
  onOpen: (key: string) => void
}) {
  const p = props.promotion
  const noun = props.noun
  switch (p.kind) {
    case 'none':
      return null
    case 'promoting':
      return (
        <Line tone="busy" icon={spinner}>
          Copying the {noun} to {p.target}.
        </Line>
      )
    case 'failed':
      return (
        <Line tone="bad" icon={<LuCircleAlert />} alert>
          Could not copy the {noun}: {promoteFailure(p.message)}
        </Line>
      )
    case 'promoted':
      return (
        <div className="flex flex-wrap items-center gap-2">
          <Line tone="good" icon={<LuCircleCheck />}>
            Copied the verified {noun} to {p.target}.
          </Line>
          <button
            type="button"
            onClick={() => props.onOpen(p.target)}
            className={pressClass}
          >
            <LuFolderOpen aria-hidden />
            Open {noun}
          </button>
        </div>
      )
  }
}

// FilesList lists the shown tree's files as the service verified them.
function FilesList({ files }: { files: ArtifactFiles }) {
  switch (files.kind) {
    case 'none':
      return null
    case 'reading':
      return (
        <Line tone="busy" icon={spinner}>
          Reading and hashing every file.
        </Line>
      )
    case 'failed':
      return (
        <Line tone="bad" icon={<LuCircleAlert />} alert>
          Could not read the files: {files.message}
        </Line>
      )
    case 'read': {
      const entries = files.manifest.entries ?? []
      return (
        <div className="flex flex-col gap-1">
          {files.verified ? (
            <Line tone="good" icon={<LuCircleCheck />}>
              {entries.length} files match their recorded hashes.
            </Line>
          ) : (
            <Line tone="bad" icon={<LuCircleAlert />} alert>
              The files do not match the verified tree.
            </Line>
          )}
          <ul aria-label="Files" className="flex flex-col">
            {entries.map((f) => (
              <li key={f.path} className="flex justify-between gap-x-3 py-0.5">
                <span className="min-w-0 truncate font-mono">
                  {f.path}
                  {f.symlinkTarget ? ` → ${f.symlinkTarget}` : ''}
                </span>
                <span className="text-foreground-alt shrink-0 tabular-nums">
                  {bytesText(f.size)}
                </span>
              </li>
            ))}
          </ul>
        </div>
      )
    }
  }
}

// Preview shows what the plan builds and reuses, and why.
function Preview({ preview }: { preview: BuildPreview }) {
  const nodes = preview.nodes ?? []
  const removed = preview.removedPackages ?? []
  const downloads = preview.requiredDownloads ?? []
  const steps = preview.assemblySteps ?? []
  return (
    <section aria-label="Build plan" className="flex flex-col gap-2">
      <h4 className="text-foreground-alt font-medium">Plan</h4>
      <FactList dense>
        <FactRow
          label="Builds"
          value={count(preview.buildCount ?? 0, 'package')}
          kind="text"
          control={null}
        />
        <FactRow
          label="Reuses"
          value={count(preview.reuseCount ?? 0, 'package')}
          kind="text"
          control={null}
        />
        <FactRow
          label="Downloads"
          value={count(downloads.length, 'archive')}
          kind="text"
          control={null}
        />
        <FactRow
          label="Takes about"
          value={durationText(
            preview.estimatedDurationKnown,
            preview.estimatedDurationSeconds,
          )}
          kind="text"
          control={null}
        />
      </FactList>
      {removed.length > 0 && (
        <p className="text-foreground-alt">
          No longer built: {removed.join(', ')}
        </p>
      )}
      {nodes.length > 0 && (
        <details className="flex flex-col gap-1">
          <summary className="focus-ring min-h-viewer-press cursor-pointer content-center rounded">
            Packages in build order ({nodes.length})
          </summary>
          <ul aria-label="Packages" className="flex flex-col">
            {nodes.map((n) => (
              <PackageRow key={n.name} node={n} />
            ))}
          </ul>
        </details>
      )}
      {steps.length > 0 && (
        <p className="text-foreground-alt">
          Then assembles: {steps.map((s) => s.name).join(', ')}
        </p>
      )}
    </section>
  )
}

type PreviewNode = NonNullable<BuildPreview['nodes']>[number]

// PackageRow is one package of the plan: reused or built, and why.
function PackageRow({ node }: { node: PreviewNode }) {
  const build = node.action === PreviewAction.BUILD
  const why = node.whyNeeded?.[0]?.packages ?? []
  return (
    <li className="flex flex-col gap-1 py-1">
      <span className="flex flex-wrap items-baseline gap-x-2">
        <span className="font-mono">{node.name}</span>
        <span className="text-foreground-alt tabular-nums">{node.version}</span>
        <span className={build ? 'text-warning' : 'text-foreground-alt'}>
          {build ? 'Builds' : 'Reused'}
          {build && !!node.reasons?.length && (
            <span className="text-foreground-alt">
              : {node.reasons.map((r) => reasonLabel[r]).join(', ')}
            </span>
          )}
        </span>
        {(node.estimatedDurationKnown ?? false) && (
          <span className="text-foreground-alt/70 tabular-nums">
            {durationText(true, node.estimatedDurationSeconds)}
          </span>
        )}
      </span>
      {why.length > 1 && (
        <span className="text-foreground-alt/70">
          Needed by {why.join(' → ')}
        </span>
      )}
    </li>
  )
}

// StepList lists steps; each can show its live log, and its inputs,
// outputs and snapshot log lines fold under Details.
function StepList(props: {
  tasks: BuildTaskSnapshot[]
  logs?: TaskLogSource
  step: { runId: string; childSpaceId: string }
}) {
  return (
    <ul className="flex flex-col">
      {props.tasks.map((t) => (
        <StepRow
          key={`${props.step.runId}/${t.taskKey || t.name}`}
          task={t}
          logs={props.logs}
          step={props.step}
        />
      ))}
    </ul>
  )
}

const stateTone: Record<string, string> = {
  Running: 'text-foreground',
  Failed: 'text-destructive',
  Done: 'text-success',
}

// StepRow is one step: its name and state, a live log toggle and Details.
function StepRow(props: {
  task: BuildTaskSnapshot
  logs?: TaskLogSource
  step: { runId: string; childSpaceId: string }
}) {
  const t = props.task
  // logOpen is whether this row follows its step's log stream.
  const [logOpen, setLogOpen] = useState(false)
  const state = taskState(t)
  const canLog = !!props.logs && !!t.name && state !== 'Waiting'
  return (
    <li className="border-foreground/6 flex flex-col gap-1 border-b py-1 last:border-b-0">
      <div className="flex flex-wrap items-center gap-x-2">
        <span className="min-w-0 font-mono break-all">{t.name}</span>
        <span className={stateTone[state] ?? 'text-foreground-alt'}>
          {state}
        </span>
        {(t.failed ?? false) && t.failError && (
          <span className="text-destructive">{t.failError}</span>
        )}
        {canLog && (
          <button
            type="button"
            aria-expanded={logOpen}
            onClick={() => setLogOpen(!logOpen)}
            className={cn(pressClass, 'ml-auto')}
          >
            <LuScrollText aria-hidden />
            {logOpen
              ? 'Hide log'
              : state === 'Running'
                ? 'Show live log'
                : 'Show log'}
          </button>
        )}
      </div>
      {logOpen && props.logs && (
        <StepLog
          source={props.logs}
          step={{ ...props.step, taskName: t.name ?? '' }}
        />
      )}
      <StepDetails task={t} withLog={!props.logs} />
    </li>
  )
}
