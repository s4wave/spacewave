import { cn } from '@s4wave/web/style/utils.js'
import type { FlowgraphActivation } from '@s4wave/sdk/flowgraph/flowgraph.pb.js'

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
 * output each chose. A node the run never reached says so.
 */
export function NodeRunSection({ run }: { run: NodeRun | null }) {
  if (!run) {
    return (
      <Section title="This run">
        <span className="text-muted-foreground">
          The run has not reached this node.
        </span>
      </Section>
    )
  }
  const shown = run.activations.slice(-MAX_ACTIVATIONS).reverse()
  const hidden = run.activations.length - shown.length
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
            <ActivationRow key={a.taskKey ?? ''} activation={a} />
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
// its outcome.
function ActivationRow({ activation }: { activation: FlowgraphActivation }) {
  const task = activation.taskKey ?? ''
  const name = activation.key || task.slice(task.lastIndexOf('/') + 1) || task
  const outcome = !activation.done
    ? 'Running'
    : activation.output
      ? `→ ${activation.output}`
      : 'Done'
  return (
    <li title={task} className="flex h-6 items-center gap-2">
      <span className="text-foreground-alt min-w-0 flex-1 truncate font-mono">
        {name}
      </span>
      <span
        className={cn(
          'shrink-0',
          activation.done ? 'text-muted-foreground' : 'text-brand',
        )}
      >
        {outcome}
      </span>
    </li>
  )
}
