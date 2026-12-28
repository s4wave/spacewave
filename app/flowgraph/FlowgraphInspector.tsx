import {
  LuArrowRight,
  LuTrash2,
  LuTriangleAlert,
  LuUnlink,
  LuX,
} from 'react-icons/lu'

import type { Resource } from '@aptre/bldr-sdk/hooks/useResource.js'
import type {
  FlowgraphCopyStatus,
  FlowgraphPlacement,
} from '@s4wave/sdk/flowgraph/flowgraph.pb.js'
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
  // revision is the graph revision graph was built from.
  revision: bigint
  world: Resource<IWorldState>
  selection: Exclude<Selection, { kind: 'none' }>
  editor: FlowgraphEditor
  // runKey is the shown run, or null without one.
  runKey: string | null
  values: CableValues | null
  // nodeRuns is each node's part in the shown run, or null without one.
  nodeRuns: ReadonlyMap<string, NodeRun> | null
  onNavigate: (keys: string[]) => void
  onSelect: (selection: Selection) => void
}

/**
 * FlowgraphInspector is the panel at the canvas's right edge describing the
 * selected node or cable in full: object keys, ports, cables and the
 * actions on them. Close or Escape clears the selection.
 */
export function FlowgraphInspector({
  graph,
  revision,
  world,
  selection,
  editor,
  runKey,
  values,
  nodeRuns,
  onNavigate,
  onSelect,
}: FlowgraphInspectorProps) {
  const close = () => onSelect({ kind: 'none' })
  const node =
    selection.kind === 'node' ? graph.byId.get(selection.nodeId) : undefined
  const cable =
    selection.kind === 'cable'
      ? graph.cables.find((c) => c.id === selection.cableId)
      : undefined

  // The column spans the canvas height so the panel can grow to it, and
  // passes presses below a short panel through to the canvas.
  return (
    <div className="pointer-events-none absolute inset-y-3 right-3 flex w-80 flex-col">
      <aside
        aria-label="Inspector"
        onPointerDown={(e) => e.stopPropagation()}
        onWheel={(e) => e.stopPropagation()}
        data-interactive-content
        className="bg-background-panel border-foreground/10 shadow-menu pointer-events-auto flex max-h-full min-h-0 flex-col overflow-hidden rounded-lg border"
      >
        <div className="border-foreground/8 flex h-10 shrink-0 items-center gap-2 border-b ps-3 pe-1.5">
          {node ? (
            <span
              aria-hidden
              className="flowgraph-dot size-2 shrink-0 rounded-full"
              style={{ '--flowgraph-dot': KIND_COLOR[node.kind] }}
            />
          ) : null}
          <h2 className="text-foreground min-w-0 truncate text-sm font-semibold">
            {node ? node.id : 'Cable'}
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
            onClick={close}
            className="focus-ring text-foreground-alt hover:bg-foreground/8 hover:text-foreground ms-auto flex size-7 shrink-0 items-center justify-center rounded transition-colors"
          >
            <LuX aria-hidden className="size-3.5" />
          </button>
        </div>
        <div className="flex min-h-0 flex-col gap-4 overflow-y-auto px-3 py-3 text-xs">
          {node && nodeRuns ? (
            <NodeRunSection
              run={nodeRuns.get(node.id) ?? null}
              compositeKey={nodeStep(node.node)?.compositeFlowgraphKey ?? ''}
              onNavigate={onNavigate}
            />
          ) : null}
          {node ? (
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
          {node ? (
            <NodeDetails
              graph={graph}
              node={node}
              editor={editor}
              onNavigate={onNavigate}
              onSelect={onSelect}
            />
          ) : null}
          {cable ? (
            <CableValue
              cable={cable}
              runKey={runKey}
              values={values}
              onNavigate={onNavigate}
            />
          ) : null}
          {cable ? (
            <CableDetails cable={cable} editor={editor} onSelect={onSelect} />
          ) : null}
        </div>
      </aside>
    </div>
  )
}

// KeyLink is a full object key that opens the object.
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
      title={`Open ${objectKey}`}
      className="focus-ring text-foreground-alt hover:text-link-hover rounded-sm text-start font-mono break-all hover:underline"
    >
      {objectKey}
    </button>
  )
}

// actionClass is a full-width inspector action.
const actionClass =
  'focus-ring flex h-8 items-center justify-center gap-1.5 rounded-md border text-xs font-medium transition-colors disabled:opacity-50'

// BindingDetails names the object a node is bound to, its state and what is
// missing when it is not bound. An unbound node renders nothing.
function BindingDetails({
  node,
  onNavigate,
}: {
  node: GraphNode
  onNavigate: (keys: string[]) => void
}) {
  const objectKey = node.node.objectKey
  if (!objectKey) return null
  const status = bindingStatus(node.binding?.state ?? null)
  return (
    <Section title={node.node.reads ? 'Reads object' : 'Bound object'}>
      <KeyLink objectKey={objectKey} onNavigate={onNavigate} />
      <span
        className={cn(
          'flex w-fit items-center gap-1 rounded py-0.5 font-medium',
          // Only a filled status pads its fill; a bare label keeps the
          // key's left edge.
          (status.tone === 'error' || status.tone === 'warn') && 'px-1.5',
          BINDING_TONE_CLASS[status.tone],
        )}
      >
        {status.tone === 'error' ? (
          <LuTriangleAlert aria-hidden className="size-3" />
        ) : null}
        {status.label}
      </span>
      {status.tone === 'error' ? (
        <p className="text-muted-foreground">
          The object is missing or unreadable. Cables to its declared ports stay
          until it returns.
        </p>
      ) : null}
      {node.binding?.detail ? (
        <p className="text-muted-foreground">{node.binding.detail}</p>
      ) : null}
    </Section>
  )
}

// CopyItem is one place a node runs, with what its Device reports.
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
// cables, with Remove node at the end.
function NodeDetails({
  graph,
  node,
  editor,
  onNavigate,
  onSelect,
}: {
  graph: FlowgraphGraph
  node: GraphNode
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
      <PortList title="Inputs" ports={node.inputs} />
      <PortList title="Outputs" ports={node.outputs} />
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
    </>
  )
}

// PortList lists a node's sockets on one side with their types.
function PortList({ title, ports }: { title: string; ports: GraphPort[] }) {
  if (ports.length === 0) return null
  return (
    <Section title={title}>
      <ul className="flex flex-col gap-1">
        {ports.map((p) => (
          <li key={p.name} className="flex min-w-0 items-center gap-2">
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
        ))}
      </ul>
    </Section>
  )
}

// cableText is a cable's readable route.
function cableText(cable: GraphCable) {
  return (
    <>
      <span className="min-w-0 truncate">
        {cable.from.nodeId}.{cable.from.port}
      </span>
      <LuArrowRight
        aria-hidden
        className="text-muted-foreground size-3 shrink-0"
      />
      <span className="min-w-0 truncate">
        {cable.to.nodeId}.{cable.to.port}
      </span>
    </>
  )
}

// CableItem is one of a node's cables, selectable, with Disconnect.
function CableItem({
  cable,
  editor,
  onSelect,
}: {
  cable: GraphCable
  editor: FlowgraphEditor
  onSelect: (selection: Selection) => void
}) {
  return (
    <li className="flex h-8 min-w-0 items-center gap-1">
      <button
        type="button"
        onClick={() => onSelect({ kind: 'cable', cableId: cable.id })}
        className="focus-ring text-foreground-alt hover:text-foreground flex min-w-0 flex-1 items-center gap-1.5 rounded-sm text-start"
      >
        {cableText(cable)}
      </button>
      <button
        type="button"
        disabled={editor.busy}
        aria-label={`Disconnect ${cable.id}`}
        title="Disconnect"
        onClick={() => void editor.disconnect(cable.id)}
        className="focus-ring text-muted-foreground hover:text-error-text hover:bg-foreground/8 flex size-7 shrink-0 items-center justify-center rounded transition-colors disabled:opacity-50"
      >
        <LuUnlink aria-hidden className="size-3.5" />
      </button>
    </li>
  )
}

// CableDetails describes a selected cable's ends and type, with Disconnect.
function CableDetails({
  cable,
  editor,
  onSelect,
}: {
  cable: GraphCable
  editor: FlowgraphEditor
  onSelect: (selection: Selection) => void
}) {
  const end = (nodeId: string, port: string) => (
    <button
      type="button"
      onClick={() => onSelect({ kind: 'node', nodeId })}
      className="focus-ring text-foreground-alt hover:text-foreground rounded-sm text-start"
    >
      {nodeId}.{port}
    </button>
  )
  return (
    <>
      <Section title="From output">
        {end(cable.from.nodeId, cable.from.port)}
      </Section>
      <Section title="To input">{end(cable.to.nodeId, cable.to.port)}</Section>
      <Section title="Port type">
        <span className="text-foreground-alt flex items-center gap-2">
          <span
            aria-hidden
            className="flowgraph-dot size-2 shrink-0 rounded-full"
            style={{ '--flowgraph-dot': portColor(cable.typeId) }}
          />
          {cable.typeId || 'Unknown while an end is not declared'}
        </span>
      </Section>
      <button
        type="button"
        disabled={editor.busy}
        aria-label={`Disconnect ${cable.id}`}
        onClick={() => void editor.disconnect(cable.id)}
        className={cn(
          actionClass,
          'border-destructive/40 text-error-text hover:bg-destructive/12',
        )}
      >
        <LuUnlink aria-hidden className="size-3.5" />
        Disconnect
      </button>
    </>
  )
}
