import { cn } from '@s4wave/web/style/utils.js'
import type { FlowgraphActivation } from '@s4wave/sdk/flowgraph/flowgraph.pb.js'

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
 * phase in the shown run, why it paused, and its newest activations with the
 * output each chose. An activation opens the work it started: its Task with
 * the logs and result, or the run of its subgraph, at the Step that stopped
 * it. A node the run never reached says so.
 */
export function NodeRunSection({
  run,
  compositeKey,
  onNavigate,
}: {
  run: NodeRun | null
  // compositeKey is the Flowgraph a composite Step runs, or empty.
  compositeKey: string
  onNavigate: (keys: string[]) => void
}) {
  if (!run) {
    return (
      <Section title="This run">
        <span className="text-muted-foreground">
          The run has not reached this node.
        </span>
      </Section>
    )
  }
  const all = run.settled ? [run.settled, ...run.activations] : run.activations
  const shown = all.slice(-MAX_ACTIVATIONS).reverse()
  const hidden = all.length - shown.length
  return (
    <Section title="This run">
      <span className={cn('font-medium', PHASE_TEXT_CLASS[run.phase])}>
        {nodePhaseText(run)}
      </span>
      {run.reason ? <p className="text-foreground-alt">{run.reason}</p> : null}
      {run.spend > 0n ? (
        <span className="text-foreground-alt tabular-nums">
          Spend {run.spend.toString()}
        </span>
      ) : null}
      {shown.length > 0 ? (
        <ul aria-label="Activations, newest first" className="flex flex-col">
          {shown.map((a) => (
            <ActivationRow
              key={a.childRunKey || a.taskKey || ''}
              activation={a}
              compositeKey={compositeKey}
              onNavigate={onNavigate}
            />
          ))}
        </ul>
      ) : null}
      {hidden > 0 ? (
        <span className="text-muted-foreground">
          {hidden} older {hidden === 1 ? 'activation' : 'activations'}
        </span>
      ) : null}
    </Section>
  )
}

// ActivationRow is one activation: its key, or its Task when unkeyed, and
// its outcome. Pressing it opens the Task or the subgraph's run.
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
  const name = activation.key || task.slice(task.lastIndexOf('/') + 1) || task
  const outcome = !activation.done
    ? 'Running'
    : activation.output
      ? `→ ${activation.output}`
      : 'No output'
  return (
    <li>
      <button
        type="button"
        title={`Open ${task}`}
        disabled={!route}
        onClick={() => onNavigate([route])}
        className="focus-ring text-foreground-alt hover:text-link-hover flex h-6 w-full items-center gap-2 rounded-sm text-start hover:underline"
      >
        <span className="min-w-0 flex-1 truncate font-mono">{name}</span>
        <span
          className={cn(
            'shrink-0',
            activation.done ? 'text-muted-foreground' : 'text-brand',
          )}
        >
          {outcome}
        </span>
      </button>
    </li>
  )
}
