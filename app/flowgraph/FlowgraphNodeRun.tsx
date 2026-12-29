import { useState } from 'react'
import { LuCircleHelp, LuX } from 'react-icons/lu'

import { cn } from '@s4wave/web/style/utils.js'
import type {
  FlowgraphActivation,
  FlowgraphNode,
  FlowgraphRun,
} from '@s4wave/sdk/flowgraph/flowgraph.pb.js'
import type { ReopenedEvidence } from '@s4wave/sdk/flowgraph/evidence.js'
import {
  resolveOperationHelp,
  type OperationHelp,
} from '@s4wave/sdk/flowgraph/help.js'
import {
  compareScriptAttempts,
  type AttemptArtifact,
  type AttemptOutputComparison,
} from '@s4wave/sdk/flowgraph/script.js'

import { flowgraphRunRoute } from './flowgraphPath.js'
import { Section } from './FlowgraphSection.js'
import {
  nodePhaseText,
  type NodeRun,
  type NodeRunPhase,
} from './flowgraphRuns.js'

// PHASE_TEXT_CLASS colors a node's phase in the inspector.
const PHASE_TEXT_CLASS: Record<NodeRunPhase, string> = {
  running: 'text-brand',
  done: 'text-success',
  paused: 'text-warning',
  waiting: 'text-foreground-alt',
  cancelled: 'text-muted-foreground',
}

// MAX_ACTIVATIONS bounds the activations listed; the count names the rest.
const MAX_ACTIVATIONS = 8

/**
 * NodeRunSection is the inspector's "This run" section: the selected node's
 * phase in the shown run, why it paused (including nested causal paths),
 * pinned historical evidence gaps, attempt-labeled text logs vs structured
 * outputs, and direct Operation Help opened from any failure.
 */
export function NodeRunSection({
  run,
  compositeKey,
  onNavigate,
  node,
  flowgraphRun,
  nodeId,
  reopenedEvidence,
  attemptArtifacts,
}: {
  run: NodeRun | null
  compositeKey: string
  onNavigate: (keys: string[]) => void
  node?: FlowgraphNode
  flowgraphRun?: FlowgraphRun | null
  nodeId?: string
  reopenedEvidence?: ReopenedEvidence | null
  attemptArtifacts?:
    | ReadonlyMap<string, AttemptArtifact>
    | Record<string, AttemptArtifact>
}) {
  const comparisons = resolveAttemptComparisons(
    flowgraphRun,
    nodeId,
    attemptArtifacts,
  )
  if (!run && !reopenedEvidence && comparisons.length === 0) {
    return (
      <Section title="This run">
        <span className="text-muted-foreground">
          The run has not reached this node.
        </span>
      </Section>
    )
  }

  const all = collectActivations(run)
  const shown = all.slice(-MAX_ACTIVATIONS).reverse()
  const hidden = all.length - shown.length

  return (
    <Section title="This run">
      <NodeRunHeader
        run={run}
        executionLabel={resolveExecutionLabel(flowgraphRun, reopenedEvidence)}
      />
      <RunReasonBlock reason={run?.reason} />
      <NodeRunHelpControl
        show={isNodeRunFailure(run, comparisons)}
        node={node}
      />
      {reopenedEvidence ? (
        <PinnedEvidenceBlock evidence={reopenedEvidence} />
      ) : null}
      <AttemptComparisonsList items={comparisons} />
      <ActivationsList
        activations={shown}
        hidden={hidden}
        compositeKey={compositeKey}
        onNavigate={onNavigate}
      />
    </Section>
  )
}

function resolveAttemptComparisons(
  flowgraphRun: FlowgraphRun | null | undefined,
  nodeId: string | undefined,
  attemptArtifacts:
    | ReadonlyMap<string, AttemptArtifact>
    | Record<string, AttemptArtifact>
    | undefined,
): AttemptOutputComparison[] {
  if (!flowgraphRun || !nodeId || !attemptArtifacts) return []
  return compareScriptAttempts(flowgraphRun, nodeId, attemptArtifacts)
}

function NodeRunHeader({
  run,
  executionLabel,
}: {
  run: NodeRun | null
  executionLabel: string | null
}) {
  return (
    <>
      {executionLabel ? (
        <span className="text-muted-foreground font-medium">
          {executionLabel}
        </span>
      ) : null}
      {run ? (
        <span className={cn('font-medium', PHASE_TEXT_CLASS[run.phase])}>
          {nodePhaseText(run)}
        </span>
      ) : null}
      {run && run.spend > 0n ? (
        <span className="text-foreground-alt tabular-nums">
          Spend {run.spend.toString()}
        </span>
      ) : null}
    </>
  )
}

function NodeRunHelpControl({
  show,
  node,
}: {
  show: boolean
  node: FlowgraphNode | undefined
}) {
  const [helpOpen, setHelpOpen] = useState(false)
  if (!show || !node) return null
  const help = helpOpen ? resolveOperationHelp(node) : null
  return (
    <>
      <button
        type="button"
        onClick={() => setHelpOpen((prev) => !prev)}
        className="focus-ring border-foreground/12 text-foreground-alt hover:bg-foreground/6 hover:text-foreground flex h-6 w-fit items-center gap-1 rounded border px-2 font-medium transition-colors"
      >
        <LuCircleHelp aria-hidden className="size-3.5" />
        {helpOpen ? 'Hide Help' : 'Open Help'}
      </button>
      {help ? (
        <OperationHelpPanel help={help} onClose={() => setHelpOpen(false)} />
      ) : null}
    </>
  )
}

function collectActivations(run: NodeRun | null): FlowgraphActivation[] {
  if (!run) return []
  return run.settled ? [run.settled, ...run.activations] : run.activations
}

function isNodeRunFailure(
  run: NodeRun | null,
  comparisons: readonly AttemptOutputComparison[],
): boolean {
  return (
    run?.phase === 'paused' ||
    Boolean(run?.reason) ||
    comparisons.some((c) => !c.succeeded && Boolean(c.failureReason))
  )
}

function resolveExecutionLabel(
  flowgraphRun: FlowgraphRun | null | undefined,
  reopenedEvidence: ReopenedEvidence | null | undefined,
): string | null {
  if (flowgraphRun) {
    return flowgraphRun.standing ? 'Standing service' : 'Completed attempt'
  }
  if (!reopenedEvidence) return null
  return reopenedEvidence.pinned.kind === 'standing-service'
    ? 'Standing service'
    : 'Completed attempt'
}

function RunReasonBlock({ reason }: { reason?: string }) {
  if (!reason) return null
  return (
    <div className="flex flex-col gap-1">
      <p className="text-foreground-alt">{reason}</p>
      {reason.includes(' -> ') ? (
        <p className="text-muted-foreground text-metadata font-mono">
          Causal path: {reason}
        </p>
      ) : null}
    </div>
  )
}

function OperationHelpPanel({
  help,
  onClose,
}: {
  help: OperationHelp
  onClose: () => void
}) {
  return (
    <div
      role="region"
      aria-label={`Help: ${help.title}`}
      className="border-foreground/10 bg-background-canvas flex flex-col gap-1.5 rounded border p-2"
    >
      <div className="flex items-center justify-between gap-2">
        <span className="text-foreground font-semibold">{help.title}</span>
        <button
          type="button"
          aria-label="Close help"
          onClick={onClose}
          className="focus-ring text-muted-foreground hover:text-foreground flex size-5 items-center justify-center rounded"
        >
          <LuX aria-hidden className="size-3" />
        </button>
      </div>
      <p className="text-foreground-alt">{help.summary}</p>
      {help.example ? (
        <code className="bg-foreground/5 text-metadata rounded px-1.5 py-0.5 font-mono">
          {help.example}
        </code>
      ) : null}
      {help.troubleshooting.length > 0 ? (
        <ul className="text-muted-foreground list-disc space-y-0.5 ps-4">
          {help.troubleshooting.map((tip) => (
            <li key={tip}>{tip}</li>
          ))}
        </ul>
      ) : null}
    </div>
  )
}

function AttemptComparisonsList({
  items,
}: {
  items: readonly AttemptOutputComparison[]
}) {
  if (items.length === 0) return null
  return (
    <ul aria-label="Attempt outputs" className="flex flex-col gap-2">
      {items.map((item) => (
        <AttemptComparisonCard
          key={`${item.attempt}-${item.taskKey ?? ''}`}
          item={item}
        />
      ))}
    </ul>
  )
}

function AttemptComparisonCard({ item }: { item: AttemptOutputComparison }) {
  return (
    <li className="border-foreground/10 flex flex-col gap-1 rounded border p-2">
      <div className="flex items-center justify-between gap-2">
        <span className="text-foreground font-medium">{item.label}</span>
        <span
          className={cn(
            'font-medium',
            item.succeeded ? 'text-success' : 'text-warning',
          )}
        >
          {item.succeeded ? 'Succeeded' : 'Failed'}
        </span>
      </div>
      {item.failureReason ? (
        <p className="text-warning">{item.failureReason}</p>
      ) : null}
      {item.textLog ? (
        <div>
          <span className="text-muted-foreground block">Text log</span>
          <pre className="bg-foreground/5 text-metadata overflow-x-auto rounded p-1 font-mono whitespace-pre-wrap">
            {item.textLog}
          </pre>
        </div>
      ) : null}
      {item.structuredRaw ? (
        <div>
          <span className="text-muted-foreground block">Structured output</span>
          <pre className="bg-foreground/5 text-metadata overflow-x-auto rounded p-1 font-mono whitespace-pre-wrap">
            {item.structuredRaw}
          </pre>
        </div>
      ) : null}
      {item.parseError ? (
        <p className="text-error-text">{item.parseError}</p>
      ) : null}
    </li>
  )
}

function PinnedEvidenceBlock({ evidence }: { evidence: ReopenedEvidence }) {
  const { pinned, serviceMoved, currentHostDeviceKeys, gaps } = evidence
  return (
    <div
      role="region"
      aria-label="Pinned evidence"
      className="border-foreground/10 flex flex-col gap-1 rounded border p-2"
    >
      <span className="text-foreground font-medium">Pinned result</span>
      {pinned.hostDeviceKey ? (
        <span className="text-foreground-alt font-mono">
          Recorded host: {pinned.hostLabel || pinned.hostDeviceKey}
        </span>
      ) : null}
      {pinned.flowgraphRevision ? (
        <span className="text-foreground-alt">
          Revision: {pinned.flowgraphRevision.toString()}
        </span>
      ) : null}
      {pinned.startedAt ? (
        <span className="text-foreground-alt">
          Time: {pinned.startedAt.toISOString()}
        </span>
      ) : null}
      {serviceMoved && currentHostDeviceKeys.length > 0 ? (
        <span className="text-warning">
          Live service moved to {currentHostDeviceKeys.join(', ')}
        </span>
      ) : null}
      {gaps.length > 0 ? (
        <ul
          aria-label="Missing evidence"
          className="text-warning flex flex-col gap-0.5"
        >
          {gaps.map((gap) => (
            <li key={`${gap.code}-${gap.detail}`}>
              Missing evidence ({gap.code}): {gap.detail}
            </li>
          ))}
        </ul>
      ) : null}
    </div>
  )
}

function ActivationsList({
  activations,
  hidden,
  compositeKey,
  onNavigate,
}: {
  activations: readonly FlowgraphActivation[]
  hidden: number
  compositeKey: string
  onNavigate: (keys: string[]) => void
}) {
  if (activations.length === 0) return null
  return (
    <>
      <ul aria-label="Activations, newest first" className="flex flex-col">
        {activations.map((a) => (
          <ActivationRow
            key={`${a.attempt ?? 0}-${a.childRunKey || a.taskKey || ''}`}
            activation={a}
            compositeKey={compositeKey}
            onNavigate={onNavigate}
          />
        ))}
      </ul>
      {hidden > 0 ? (
        <span className="text-muted-foreground">
          {hidden} older {hidden === 1 ? 'activation' : 'activations'}
        </span>
      ) : null}
    </>
  )
}

function formatAttemptTag(activation: FlowgraphActivation): string {
  if (!activation.attempt) return ''
  return activation.flowgraphRevision
    ? `Attempt #${activation.attempt} (rev ${activation.flowgraphRevision.toString()})`
    : `Attempt #${activation.attempt}`
}

function activationOutcomeTone(activation: FlowgraphActivation): string {
  if (!activation.done) return 'text-brand'
  return activation.output ? 'text-success' : 'text-warning'
}

// ActivationRow is one activation: its attempt/revision label, key or Task, and
// outcome. Pressing it opens the Task or the subgraph's run.
function ActivationRow({
  activation,
  compositeKey,
  onNavigate,
}: {
  activation: FlowgraphActivation
  compositeKey: string
  onNavigate: (keys: string[]) => void
}) {
  const childRun = activation.childRunKey ?? ''
  const task = childRun || (activation.taskKey ?? '')
  const route =
    childRun && compositeKey ? flowgraphRunRoute(compositeKey, childRun) : task
  const outcome = activation.done ? activation.output || 'paused' : 'running'
  const attemptTag = formatAttemptTag(activation)
  const name = activation.key || attemptTag || shortTask(task)

  return (
    <li>
      <button
        type="button"
        disabled={!route}
        title={task ? `Open ${task}` : undefined}
        onClick={() => route && onNavigate([route])}
        className="focus-ring text-foreground-alt hover:bg-foreground/6 hover:text-foreground flex h-6 w-full items-center gap-2 rounded px-1.5 text-start transition-colors disabled:opacity-50"
      >
        <span className="min-w-0 truncate font-mono">{name}</span>
        {attemptTag && name !== attemptTag ? (
          <span className="text-muted-foreground shrink-0">{attemptTag}</span>
        ) : null}
        <span
          className={cn('ms-auto shrink-0', activationOutcomeTone(activation))}
        >
          {outcome}
        </span>
      </button>
    </li>
  )
}

// shortTask is a Task or run key's last segment.
function shortTask(key: string): string {
  const i = key.lastIndexOf('/')
  return i >= 0 && i < key.length - 1 ? key.slice(i + 1) : key || 'activation'
}
