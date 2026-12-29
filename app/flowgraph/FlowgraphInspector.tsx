import {
  LuArrowRight,
  LuTrash2,
  LuTriangleAlert,
  LuUnlink,
  LuX,
} from 'react-icons/lu'

import type { Resource } from '@aptre/bldr-sdk/hooks/useResource.js'
import {
  describeNodeCost,
  type NodeCostSummary,
} from '@s4wave/sdk/flowgraph/cost.js'
import type { ReopenedEvidence } from '@s4wave/sdk/flowgraph/evidence.js'
import type {
  FlowgraphCopyStatus,
  FlowgraphPlacement,
  FlowgraphRun,
  FlowgraphSnapshot,
} from '@s4wave/sdk/flowgraph/flowgraph.pb.js'
import {
  classifyNodeOwnership,
  inspectFlowgraphConnections,
  type BrokenConnectionRecord,
  type ConnectionInspection,
  type NodeOwnership,
} from '@s4wave/sdk/flowgraph/ownership.js'
import type { AttemptArtifact } from '@s4wave/sdk/flowgraph/script.js'
import {
  traceFlowgraphNode,
  type FlowgraphNodeTrace,
} from '@s4wave/sdk/flowgraph/trace.js'
import type { IWorldState } from '@s4wave/sdk/world/world-state.js'
import { cn } from '@s4wave/web/style/utils.js'

import { CableValue, type CableValues } from './FlowgraphCableValue.js'
import { FlowgraphNodeSettings } from './FlowgraphNodeSettings.js'
import type { FlowgraphEditor } from './useFlowgraphEditor.js'
import { NodeRunSection } from './FlowgraphNodeRun.js'
import { Section } from './FlowgraphSection.js'
import type { NodeRun } from './flowgraphRuns.js'
import type { Selection } from './flowgraphCanvasState.js'
import {
  nodeRequirements,
  nodeStep,
  requirementsText,
  type FlowgraphGraph,
  type GraphCable,
  type GraphNode,
  type GraphPort,
} from './flowgraphGraph.js'
import {
  BINDING_TONE_CLASS,
  KIND_COLOR,
  bindingStatus,
  copyStatus,
  placementLabel,
  portColor,
} from './flowgraphStyle.js'

// FlowgraphInspectorProps configures FlowgraphInspector.
export interface FlowgraphInspectorProps {
  graph: FlowgraphGraph
  revision: bigint
  world: Resource<IWorldState>
  selection: Exclude<Selection, { kind: 'none' }>
  editor: FlowgraphEditor
  runKey: string | null
  values: CableValues | null
  nodeRuns: ReadonlyMap<string, NodeRun> | null
  onNavigate: (keys: string[]) => void
  onSelect: (selection: Selection) => void
  flowgraphKey?: string
  snapshot?: FlowgraphSnapshot | null
  brokenConnections?: readonly BrokenConnectionRecord[]
  shownRun?: FlowgraphRun | null
  reopenedEvidence?: ReopenedEvidence | null
  attemptArtifacts?:
    | ReadonlyMap<string, AttemptArtifact>
    | Record<string, AttemptArtifact>
}

/**
 * FlowgraphInspector is the panel at the canvas's right edge describing the
 * selected node, pinned node+port, or cable in full: ownership, repair status,
 * upfront costs, waiting trace, object keys, ports, cables, and run evidence.
 * Close or Escape clears the selection.
 */
export function FlowgraphInspector(props: FlowgraphInspectorProps) {
  const { graph, selection, onSelect } = props
  const close = () => onSelect({ kind: 'none' })
  const node = resolveSelectedNode(graph, selection)
  const cable =
    selection.kind === 'cable'
      ? graph.cables.find((c) => c.id === selection.cableId)
      : undefined
  const heading = inspectorHeading(selection, node)

  return (
    <div className="pointer-events-none absolute inset-y-3 right-3 flex w-80 flex-col">
      <aside
        aria-label="Inspector"
        onPointerDown={(e) => e.stopPropagation()}
        onWheel={(e) => e.stopPropagation()}
        data-interactive-content
        className="bg-background-panel border-foreground/10 shadow-menu pointer-events-auto flex max-h-full min-h-0 flex-col overflow-hidden rounded-lg border"
      >
        <InspectorHeader heading={heading} node={node} onClose={close} />
        <div className="flex min-h-0 flex-col gap-4 overflow-y-auto px-3 py-3 text-xs">
          <PinnedTargetSection
            selection={selection}
            nodePresent={Boolean(node)}
            revision={props.revision}
          />
          {node ? <SelectedNodeSections {...props} node={node} /> : null}
          {cable ? <SelectedCableSection {...props} cable={cable} /> : null}
        </div>
      </aside>
    </div>
  )
}

function resolveSelectedNode(
  graph: FlowgraphGraph,
  selection: Exclude<Selection, { kind: 'none' }>,
): GraphNode | undefined {
  if (selection.kind === 'node' || selection.kind === 'port') {
    return graph.byId.get(selection.nodeId)
  }
  return undefined
}

function inspectorHeading(
  selection: Exclude<Selection, { kind: 'none' }>,
  node: GraphNode | undefined,
): string {
  if (selection.kind === 'port') return `${selection.nodeId}.${selection.port}`
  return node ? node.id : 'Cable'
}

function InspectorHeader({
  heading,
  node,
  onClose,
}: {
  heading: string
  node: GraphNode | undefined
  onClose: () => void
}) {
  return (
    <div className="border-foreground/8 flex h-10 shrink-0 items-center gap-2 border-b ps-3 pe-1.5">
      {node ? (
        <span
          aria-hidden
          className="flowgraph-dot size-2 shrink-0 rounded-full"
          style={{ '--flowgraph-dot': KIND_COLOR[node.kind] }}
        />
      ) : null}
      <h2 className="text-foreground min-w-0 truncate text-sm font-semibold">
        {heading}
      </h2>
      {node ? (
        <span className="text-muted-foreground shrink-0 truncate text-xs">
          {node.kindLabel}
        </span>
      ) : null}
      <button
        type="button"
        aria-label="Close inspector"
        title="Close (Esc)"
        onClick={onClose}
        className="focus-ring text-foreground-alt hover:bg-foreground/8 hover:text-foreground ms-auto flex size-7 shrink-0 items-center justify-center rounded transition-colors"
      >
        <LuX aria-hidden className="size-3.5" />
      </button>
    </div>
  )
}

function PinnedTargetSection({
  selection,
  nodePresent,
  revision,
}: {
  selection: Exclude<Selection, { kind: 'none' }>
  nodePresent: boolean
  revision: bigint
}) {
  if (selection.kind !== 'port') return null
  const revSuffix = selection.revision
    ? ` @ rev ${selection.revision.toString()}`
    : ''
  const revParen = selection.revision
    ? ` (rev ${selection.revision.toString()})`
    : ''
  return (
    <Section title="Pinned target">
      <span className="text-foreground-alt font-mono">
        {selection.nodeId}.{selection.port}
        {revSuffix}
      </span>
      {!nodePresent ? (
        <p className="text-warning">
          This event remains pinned to {selection.nodeId}.{selection.port}
          {revParen}, which is not present in rev {revision.toString()}.
        </p>
      ) : null}
    </Section>
  )
}

function SelectedNodeSections(
  props: FlowgraphInspectorProps & { node: GraphNode },
) {
  const {
    graph,
    revision,
    world,
    selection,
    editor,
    nodeRuns,
    onNavigate,
    onSelect,
    flowgraphKey = '',
    snapshot = null,
    brokenConnections = [],
    shownRun = null,
    reopenedEvidence = null,
    attemptArtifacts,
    node,
  } = props
  const selectedPort = selection.kind === 'port' ? selection.port : undefined
  const ownership = classifyNodeOwnership(node.id, node.node)
  const cost = describeNodeCost(node.node)
  const trace = snapshot
    ? traceFlowgraphNode(flowgraphKey, snapshot, node.id, {
        canEdit: true,
        canReadLogs: true,
      })
    : null
  const nodeConnections = snapshot
    ? inspectFlowgraphConnections(snapshot, brokenConnections).filter(
        (c) => c.outputNode === node.id || c.inputNode === node.id,
      )
    : []

  return (
    <>
      {nodeRuns || reopenedEvidence || attemptArtifacts ? (
        <NodeRunSection
          run={nodeRuns?.get(node.id) ?? null}
          compositeKey={nodeStep(node.node)?.compositeFlowgraphKey ?? ''}
          onNavigate={onNavigate}
          node={node.node}
          flowgraphRun={shownRun}
          nodeId={node.id}
          reopenedEvidence={reopenedEvidence}
          attemptArtifacts={attemptArtifacts}
        />
      ) : null}
      <OwnershipSection ownership={ownership} />
      <CostSection cost={cost} />
      <TraceSection trace={trace} />
      <MonitorsSection connections={nodeConnections} />
      {!ownership.managed ? (
        <Section title="Settings">
          <FlowgraphNodeSettings
            key={node.id}
            node={node}
            revision={revision}
            world={world}
            editor={editor}
          />
        </Section>
      ) : null}
      <NodeDetails
        graph={graph}
        node={node}
        selectedPort={selectedPort}
        managed={ownership.managed}
        editor={editor}
        onNavigate={onNavigate}
        onSelect={onSelect}
      />
    </>
  )
}

function OwnershipSection({ ownership }: { ownership: NodeOwnership }) {
  return (
    <Section title="Ownership">
      <span className="text-foreground-alt">
        Owned by{' '}
        <span className="text-foreground font-medium">{ownership.owner}</span>{' '}
        (edit via <span className="font-mono">{ownership.editableVia}</span>)
      </span>
      {ownership.managed ? (
        <p className="text-muted-foreground">
          Managed node changes route through its owner. Authorized monitors may
          attach to exposed outputs.
        </p>
      ) : null}
    </Section>
  )
}

function CostSection({ cost }: { cost: NodeCostSummary }) {
  if (cost.items.length === 0) return null
  return (
    <Section title="Estimated cost">
      <div className="flex flex-wrap gap-1">
        {cost.costsMoney ? (
          <span className="bg-warning/15 text-warning rounded px-1.5 py-px font-medium">
            Costs money
          </span>
        ) : null}
        {cost.costsTime ? (
          <span className="bg-foreground/8 text-foreground-alt rounded px-1.5 py-px font-medium">
            Costs time
          </span>
        ) : null}
        {cost.hasExternalEffect ? (
          <span className="bg-destructive/15 text-error-text rounded px-1.5 py-px font-medium">
            External action
          </span>
        ) : null}
      </div>
      <ul className="flex flex-col gap-0.5">
        {cost.items.map((item) => (
          <li
            key={`${item.kind}-${item.label}`}
            className="text-foreground-alt"
          >
            <span className="text-foreground font-medium">{item.label}:</span>{' '}
            {item.detail}
          </li>
        ))}
      </ul>
    </Section>
  )
}

function TraceSection({ trace }: { trace: FlowgraphNodeTrace | null }) {
  if (!trace?.firstMissingLink) return null
  const denied = trace.actions.filter((a) => !a.allowed)
  return (
    <Section title="Trace">
      <p className="text-warning">
        First missing link ({trace.firstMissingLink.stage} @{' '}
        <span className="font-mono">{trace.firstMissingLink.source}</span>):{' '}
        {trace.firstMissingLink.detail}
      </p>
      {denied.length > 0 ? (
        <ul aria-label="Action permissions" className="flex flex-col gap-0.5">
          {denied.map((a) => (
            <li key={a.action} className="text-muted-foreground">
              <span className="font-mono">{a.action}</span> denied (
              {a.deniedCode}): {a.deniedReason}
            </li>
          ))}
        </ul>
      ) : null}
    </Section>
  )
}

function MonitorsSection({
  connections,
}: {
  connections: readonly ConnectionInspection[]
}) {
  const relevant = connections.filter((c) => c.needsRepair || c.isMonitor)
  if (relevant.length === 0) return null
  return (
    <Section title="Monitors and repair">
      <ul className="flex flex-col gap-1">
        {relevant.map((c) => (
          <li
            key={`${c.broken ? 'broken' : 'live'}-${c.connectionId}`}
            className="flex flex-col gap-0.5"
          >
            <span className="text-foreground-alt font-mono">
              {c.outputNode}.{c.outputPort} → {c.inputNode}.{c.inputPort}
            </span>
            <span className={c.needsRepair ? 'text-warning' : 'text-success'}>
              {c.needsRepair
                ? `Needs repair: ${c.repairReason}`
                : 'Monitor survived'}
            </span>
          </li>
        ))}
      </ul>
    </Section>
  )
}

function SelectedCableSection(
  props: FlowgraphInspectorProps & { cable: GraphCable },
) {
  const {
    cable,
    snapshot = null,
    brokenConnections = [],
    runKey,
    values,
    editor,
    onNavigate,
    onSelect,
  } = props
  const inspection = snapshot
    ? (inspectFlowgraphConnections(snapshot, brokenConnections).find(
        (c) => c.connectionId === cable.id,
      ) ?? null)
    : null
  return (
    <CableDetails
      cable={cable}
      inspection={inspection}
      runKey={runKey}
      values={values}
      editor={editor}
      onNavigate={onNavigate}
      onSelect={onSelect}
    />
  )
}

// BindingDetails shows the bound object, its type and declared ports, or what
// is missing when it is absent or unregistered.
function BindingDetails({
  node,
  onNavigate,
}: {
  node: GraphNode
  onNavigate: (keys: string[]) => void
}) {
  const b = node.binding
  if (!b) return null
  const badge = bindingStatus(b.state ?? null)
  return (
    <Section title={node.node.reads ? 'Reads object' : 'Bound object'}>
      <KeyLink objectKey={b.objectKey ?? ''} onNavigate={onNavigate} />
      <div className="flex flex-wrap items-center gap-2">
        <span
          className={cn(
            'rounded px-1.5 py-px font-medium',
            BINDING_TONE_CLASS[badge.tone],
          )}
        >
          {badge.label}
        </span>
        {b.typeId ? (
          <span className="text-muted-foreground font-mono">{b.typeId}</span>
        ) : null}
      </div>
      {b.detail ? <p className="text-foreground-alt">{b.detail}</p> : null}
    </Section>
  )
}

// CopyItem shows one placement copy and what its Device reports about it.
function CopyItem({
  placement,
  status,
  onNavigate,
}: {
  placement: FlowgraphPlacement
  status: FlowgraphCopyStatus | null
  onNavigate: (keys: string[]) => void
}) {
  const shown = status ? copyStatus(status.state) : null
  return (
    <li className="flex flex-col gap-0.5">
      <span className="flex items-center gap-2">
        <span className="text-muted-foreground">
          {placementLabel(placement.kind)}
        </span>
        {shown ? (
          <span
            className={cn(
              'rounded px-1.5 py-px font-medium',
              BINDING_TONE_CLASS[shown.tone],
            )}
          >
            {shown.label}
          </span>
        ) : null}
      </span>
      {placement.objectKey ? (
        <KeyLink objectKey={placement.objectKey} onNavigate={onNavigate} />
      ) : null}
      {status?.detail ? (
        <p className="text-foreground-alt">{status.detail}</p>
      ) : null}
    </li>
  )
}

// NodeDetails lists a node's object, placement, Step settings, ports and
// cables, with Remove node at the end (omitted for controller-managed nodes).
function NodeDetails({
  graph,
  node,
  selectedPort,
  managed,
  editor,
  onNavigate,
  onSelect,
}: {
  graph: FlowgraphGraph
  node: GraphNode
  selectedPort?: string
  managed: boolean
  editor: FlowgraphEditor
  onNavigate: (keys: string[]) => void
  onSelect: (selection: Selection) => void
}) {
  const step = nodeStep(node.node)
  const composite = step?.compositeFlowgraphKey
  const req = nodeRequirements(node.node)
  const cables = graph.cables.filter(
    (c) => c.from.nodeId === node.id || c.to.nodeId === node.id,
  )

  return (
    <>
      {node.draft ? (
        <Section title="Draft, cannot run here">
          <p className="text-warning">{node.draft}</p>
        </Section>
      ) : null}
      {composite ? (
        <Section title="Subgraph">
          <KeyLink objectKey={composite} onNavigate={onNavigate} />
        </Section>
      ) : null}
      <BindingDetails node={node} onNavigate={onNavigate} />
      {node.status?.waiting ? (
        <Section title="Pending">
          <p className="text-warning">{node.status.waiting}</p>
        </Section>
      ) : null}
      {node.copies.length > 0 ? (
        <Section title="Placed on">
          <ul className="flex flex-col gap-1.5">
            {node.copies.map((p) => (
              <CopyItem
                key={`${p.kind ?? 0}-${p.objectKey ?? ''}`}
                placement={p}
                status={
                  node.status?.copies?.find(
                    (copy) => copy.deviceKey === p.objectKey,
                  ) ?? null
                }
                onNavigate={onNavigate}
              />
            ))}
          </ul>
        </Section>
      ) : null}
      {req ? (
        <Section title="Requirements">
          <span className="text-foreground-alt">{requirementsText(req)}</span>
        </Section>
      ) : null}
      {step?.prompt ? (
        <Section title="Prompt">
          <p className="text-foreground-alt line-clamp-6 whitespace-pre-wrap">
            {step.prompt}
          </p>
        </Section>
      ) : null}
      <PortList
        title="Inputs"
        ports={node.inputs}
        selectedPort={selectedPort}
      />
      <PortList
        title="Outputs"
        ports={node.outputs}
        selectedPort={selectedPort}
      />
      <Section title={`Cables (${cables.length})`}>
        {cables.length === 0 ? (
          <span className="text-muted-foreground">
            Drag from an output pin to an input pin to connect.
          </span>
        ) : (
          <ul className="flex flex-col">
            {cables.map((c) => (
              <CableItem
                key={c.id}
                cable={c}
                editor={editor}
                onSelect={onSelect}
              />
            ))}
          </ul>
        )}
      </Section>
      {!managed ? (
        <button
          type="button"
          disabled={editor.busy}
          aria-label={`Remove node ${node.id}`}
          onClick={() => void editor.removeNode(node.id)}
          className="focus-ring text-error-text hover:bg-destructive/12 -ms-2 flex h-7 w-fit items-center gap-1.5 rounded-md px-2 text-xs font-medium transition-colors disabled:opacity-50"
        >
          <LuTrash2 aria-hidden className="size-3.5" />
          Remove node
        </button>
      ) : null}
    </>
  )
}

// PortList lists a node's sockets on one side with their types and highlights any pinned port.
function PortList({
  title,
  ports,
  selectedPort,
}: {
  title: string
  ports: GraphPort[]
  selectedPort?: string
}) {
  if (ports.length === 0) return null
  return (
    <Section title={title}>
      <ul className="flex flex-col gap-1">
        {ports.map((p) => {
          const pinned = selectedPort === p.name
          return (
            <li
              key={p.name}
              data-selected-port={pinned ? 'true' : undefined}
              className={cn(
                'flex min-w-0 items-center gap-2 rounded px-1 py-0.5',
                pinned && 'bg-brand/12 text-foreground font-medium',
              )}
            >
              <span
                aria-hidden
                className="flowgraph-dot size-2 shrink-0 rounded-full"
                style={{ '--flowgraph-dot': portColor(p.typeId) }}
              />
              <span className="text-foreground-alt min-w-0 truncate">
                {p.name}
              </span>
              <span className="text-muted-foreground ms-auto shrink-0">
                {p.missing ? 'not declared' : p.typeId}
              </span>
            </li>
          )
        })}
      </ul>
    </Section>
  )
}

// cableText is a cable's readable route.
function cableText(cable: GraphCable): string {
  return `${cable.from.nodeId}.${cable.from.port} → ${cable.to.nodeId}.${cable.to.port}`
}

// CableItem is one cable row in a node's inspector, with a disconnect press.
function CableItem({
  cable,
  editor,
  onSelect,
}: {
  cable: GraphCable
  editor: FlowgraphEditor
  onSelect: (selection: Selection) => void
}) {
  const text = cableText(cable)
  return (
    <li className="flex items-center gap-1">
      <button
        type="button"
        onClick={() => onSelect({ kind: 'cable', cableId: cable.id })}
        className="focus-ring text-foreground-alt hover:bg-foreground/6 hover:text-foreground -ms-1.5 flex h-6 min-w-0 flex-1 items-center rounded px-1.5 text-start font-mono transition-colors"
      >
        <span className="truncate">{text}</span>
      </button>
      <button
        type="button"
        disabled={editor.busy}
        aria-label={`Remove cable ${text}`}
        title="Remove cable"
        onClick={() => void editor.disconnect(cable.id)}
        className="focus-ring text-muted-foreground hover:bg-destructive/12 hover:text-error-text flex size-6 shrink-0 items-center justify-center rounded transition-colors disabled:opacity-50"
      >
        <LuUnlink aria-hidden className="size-3" />
      </button>
    </li>
  )
}

// CableDetails shows a selected cable's ends, ownership, repair status, type and Remove action.
function CableDetails({
  cable,
  inspection,
  runKey,
  values,
  editor,
  onNavigate,
  onSelect,
}: {
  cable: GraphCable
  inspection: ConnectionInspection | null
  runKey: string | null
  values: CableValues | null
  editor: FlowgraphEditor
  onNavigate: (keys: string[]) => void
  onSelect: (selection: Selection) => void
}) {
  return (
    <>
      <Section title="Route">
        <div className="flex flex-wrap items-center gap-1.5 font-mono">
          <button
            type="button"
            onClick={() =>
              onSelect({ kind: 'node', nodeId: cable.from.nodeId })
            }
            className="focus-ring text-foreground hover:underline"
          >
            {cable.from.nodeId}.{cable.from.port}
          </button>
          <LuArrowRight
            aria-hidden
            className="text-muted-foreground size-3 shrink-0"
          />
          <button
            type="button"
            onClick={() => onSelect({ kind: 'node', nodeId: cable.to.nodeId })}
            className="focus-ring text-foreground hover:underline"
          >
            {cable.to.nodeId}.{cable.to.port}
          </button>
        </div>
        {cable.typeId ? (
          <span className="text-muted-foreground font-mono">
            {cable.typeId}
          </span>
        ) : (
          <span className="text-warning flex items-center gap-1">
            <LuTriangleAlert aria-hidden className="size-3 shrink-0" />
            Port not declared
          </span>
        )}
      </Section>
      {inspection ? (
        <Section title="Ownership">
          <span className="text-foreground-alt">
            Cable owned by{' '}
            <span className="text-foreground font-medium">
              {inspection.owner}
            </span>
            {inspection.isMonitor ? ' (monitor on managed output)' : ''}
          </span>
          {inspection.needsRepair ? (
            <p className="text-warning">
              Needs repair: {inspection.repairReason}
            </p>
          ) : null}
        </Section>
      ) : null}
      {runKey && values ? (
        <CableValue
          cable={cable}
          runKey={runKey}
          values={values}
          onNavigate={onNavigate}
        />
      ) : null}
      <button
        type="button"
        disabled={editor.busy}
        aria-label={`Disconnect ${cable.id}`}
        onClick={() => void editor.disconnect(cable.id)}
        className="focus-ring text-error-text hover:bg-destructive/12 -ms-2 flex h-7 w-fit items-center gap-1.5 rounded-md px-2 text-xs font-medium transition-colors disabled:opacity-50"
      >
        <LuUnlink aria-hidden className="size-3.5" />
        Remove cable
      </button>
    </>
  )
}

// KeyLink opens another Space object in the Space container.
function KeyLink({
  objectKey,
  onNavigate,
}: {
  objectKey: string
  onNavigate: (keys: string[]) => void
}) {
  return (
    <button
      type="button"
      onClick={() => onNavigate([objectKey])}
      className="focus-ring text-foreground hover:bg-foreground/6 -mx-1.5 w-fit max-w-full truncate rounded px-1.5 py-0.5 text-start font-mono transition-colors"
    >
      {objectKey}
    </button>
  )
}
