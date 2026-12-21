import type { ReactNode } from 'react'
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
} from './build-run.js'
import { fieldClass, pressClass } from './setup-styles.js'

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
  host: string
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
  return (
    <div className="flex flex-col gap-5 text-xs">
      {p.writer && <PlanForm {...p} />}
      {p.block && <p className="text-foreground-alt">{p.block}</p>}
      {p.model.problem && (
        <Line tone="bad" icon={<LuCircleAlert />} alert>
          {p.model.problem}
        </Line>
      )}
      {p.model.watchLost && <WatchLost {...p} message={p.model.watchLost} />}
      {run && <RunSection {...p} run={run} />}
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

// RunSection shows the run: its outcome, facts, presses, plan and outputs.
function RunSection(p: BuildPanelProps & { run: BuildRunSnapshot }) {
  const { run } = p
  return (
    <section aria-label="Build run" className="flex flex-col gap-3">
      <h3 className="text-foreground-alt font-medium">{phaseLabel[p.phase]}</h3>
      <PhaseLine phase={p.phase} run={run} saved={p.savedRevision} />
      {(p.presses.has('start') || p.presses.has('cancel')) && (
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
      )}
      <FactList dense>
        <FactRow label="Run" value={run.runId ?? ''} />
        <FactRow
          label="Saved revision"
          value={String(run.workspaceRevision ?? 0n)}
          kind="text"
        />
        <FactRow label="Device" value={run.deviceKey ?? ''} />
        <FactRow label="Worker" value={run.workerKey ?? ''} />
        <FactRow label="Plan" value={run.planDigest ?? ''} />
        <FactRow label="Inputs" value={run.inputDigest ?? ''} />
        <FactRow label="Job" value={run.jobKey ?? ''} />
      </FactList>
      {p.phase === 'succeeded' && <Outputs {...p} run={run} />}
      {run.preview && <Preview preview={run.preview} />}
      {!!run.tasks?.length && <Tasks tasks={run.tasks} />}
    </section>
  )
}

// PhaseText words one phase from the run and the saved revision.
type PhaseText = {
  tone: Tone
  icon: ReactNode
  alert?: boolean
  text: (run: BuildRunSnapshot, saved: bigint) => ReactNode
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
  running: busy(
    (run) => `Building on ${run.deviceKey || 'the chosen Device'}.`,
  ),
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
    text: (run) =>
      `Canceled: ${reasonText(outcomeOf(run, 'canceled')?.reason, run, 'no reason given')}.`,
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
    text: (run) => {
      const o = outcomeOf(run, 'workerLost')
      const where = o?.deviceKey || run.deviceKey || 'its Device'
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

// PhaseLine states the run's phase with the service's evidence for it.
function PhaseLine(props: {
  phase: BuildPhase
  run: BuildRunSnapshot
  saved: bigint
}) {
  if (props.phase === 'failed') return <FailedLine run={props.run} />
  const t = phaseText[props.phase]
  return (
    <Line tone={t.tone} icon={t.icon} alert={t.alert}>
      {t.text(props.run, props.saved)}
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
          value={`${preview.buildCount ?? 0} packages`}
          kind="text"
        />
        <FactRow
          label="Reuses"
          value={`${preview.reuseCount ?? 0} packages`}
          kind="text"
        />
        <FactRow
          label="Downloads"
          value={`${downloads.length} archives`}
          kind="text"
        />
        <FactRow
          label="Estimated time"
          value={durationText(
            preview.estimatedDurationKnown,
            preview.estimatedDurationSeconds,
          )}
          kind="text"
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

// Tasks lists the run's steps with progressive disclosure for inputs, outputs, and logs.
function Tasks({ tasks }: { tasks: BuildTaskSnapshot[] }) {
  return (
    <section aria-label="Steps" className="flex flex-col gap-1">
      <h4 className="text-foreground-alt font-medium">Steps</h4>
      <ul className="flex flex-col">
        {tasks.map((t) => {
          const inputs = t.inputs ?? []
          const outputs = t.outputs ?? []
          const logs = t.logs ?? []
          const hasDetail =
            inputs.length > 0 || outputs.length > 0 || logs.length > 0
          return (
            <li
              key={t.taskKey || t.name}
              className="border-foreground/6 flex flex-col gap-1 border-b py-1 last:border-b-0"
            >
              <div className="flex flex-wrap items-baseline gap-x-2">
                <span className="font-mono">{t.name}</span>
                <span className="text-foreground-alt">{taskState(t)}</span>
                {(t.failed ?? false) && t.failError && (
                  <span className="text-destructive">{t.failError}</span>
                )}
              </div>
              {hasDetail && (
                <details className="flex flex-col gap-1">
                  <summary className="text-foreground-alt focus-ring cursor-pointer rounded">
                    Details ({inputs.length} inputs, {outputs.length} outputs,{' '}
                    {logs.length} log lines)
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
              )}
            </li>
          )
        })}
      </ul>
    </section>
  )
}

// taskState names a step's state without leaking raw TaskState_ enum prefixes.
function taskState(t: BuildTaskSnapshot): string {
  if (t.failed ?? false) return 'Failed'
  if (t.canceled ?? false) return 'Canceled'
  if (t.complete ?? false) return t.cachedFromTask ? 'Reused' : 'Done'
  const raw = (t.state ?? '').trim()
  if (!raw) return 'Waiting'
  const key = raw.replace(/^TaskState_/i, '').toUpperCase()
  switch (key) {
    case '':
    case 'UNSPECIFIED':
    case 'PENDING':
    case 'QUEUED':
    case 'WAITING':
      return 'Waiting'
    case 'RUNNING':
    case 'IN_PROGRESS':
      return 'Running'
    case 'COMPLETE':
    case 'COMPLETED':
    case 'SUCCEEDED':
      return t.cachedFromTask ? 'Reused' : 'Done'
    case 'FAILED':
      return 'Failed'
    case 'CANCELED':
    case 'CANCELLED':
      return 'Canceled'
    default:
      return key.charAt(0) + key.slice(1).toLowerCase().replace(/_/g, ' ')
  }
}
