import { useRef, type PointerEvent } from 'react'
import {
  LuBot,
  LuBox,
  LuCircleCheck,
  LuCpu,
  LuEye,
  LuHourglass,
  LuLayers,
  LuSlidersHorizontal,
  LuTriangleAlert,
  LuUsers,
} from 'react-icons/lu'

import { cn } from '@s4wave/web/style/utils.js'
import { FlowgraphPlacementKind } from '@s4wave/sdk/flowgraph/flowgraph.pb.js'

import {
  nodeStep,
  type GraphNode,
  type GraphPort,
  type GraphRow,
  type PortRef,
} from './flowgraphGraph.js'
import {
  HEADER_HEIGHT,
  NODE_WIDTH,
  PORT_ROW_HEIGHT,
  ROW_HEIGHT,
  SECTION_PAD,
  bodyHeight,
  nodeHeight,
  type Point,
} from './flowgraphLayout.js'
import { nodePhaseText, type NodeRun } from './flowgraphRuns.js'
import {
  BINDING_TONE_CLASS,
  KIND_COLOR,
  bindingStatus,
  placementLabel,
  portColor,
  worstCopy,
  shortKey,
} from './flowgraphStyle.js'

// DRAG_SLOP is how far, in screen pixels, a press travels before it moves
// the node instead of only selecting it.
const DRAG_SLOP = 3

// InputSocketState is how an input socket answers the cable being drawn.
// A blocked input says why it refuses the cable.
export type InputSocketState =
  | { kind: 'idle' }
  | { kind: 'target' }
  | { kind: 'blocked'; reason: string }

// FlowgraphNodeCardProps configures a FlowgraphNodeCard.
export interface FlowgraphNodeCardProps {
  node: GraphNode
  position: Point
  // scale is the viewport zoom, to turn pointer travel into graph travel.
  scale: number
  selected: boolean
  // run is the node's part in the shown run, or null when the run did not
  // reach it or no run is shown.
  run: NodeRun | null
  // connected holds "in:<port>" and "out:<port>" for each socket with a cable.
  connected: ReadonlySet<string>
  // wiringFrom is the output port this node is drawing a cable from.
  wiringFrom: string | null
  // inputState answers whether each input accepts the cable being drawn.
  inputState: (port: GraphPort) => InputSocketState
  onSelect: (nodeId: string) => void
  onMove: (nodeId: string, position: Point) => void
  onOpenSubgraph: (key: string) => void
  onOutputPress: (event: PointerEvent, from: PortRef, typeId: string) => void
  onOutputClick: (from: PortRef, typeId: string) => void
  onInputClick: (to: PortRef) => void
}

/**
 * FlowgraphNodeCard draws one node on the patch bay: a header colored by
 * kind, the node's placement and bound object, and its sockets, inputs on
 * the left edge and outputs on the right. Pressing the card selects it and
 * dragging moves it. Its size comes from flowgraphLayout, so cables meet
 * the socket pins exactly.
 */
export function FlowgraphNodeCard({
  node,
  position,
  scale,
  selected,
  run,
  connected,
  wiringFrom,
  inputState,
  onSelect,
  onMove,
  onOpenSubgraph,
  onOutputPress,
  onOutputClick,
  onInputClick,
}: FlowgraphNodeCardProps) {
  const drag = useRef<{ x: number; y: number; origin: Point; moved: boolean }>(
    null,
  )
  const composite = nodeStep(node.node)?.compositeFlowgraphKey

  // Select on press and start tracking a move, unless the press is a socket.
  const handlePointerDown = (e: PointerEvent<HTMLDivElement>) => {
    if (e.button !== 0) return
    if ((e.target as Element).closest('[data-flowgraph-socket]')) return
    e.stopPropagation()
    e.currentTarget.setPointerCapture?.(e.pointerId)
    drag.current = {
      x: e.clientX,
      y: e.clientY,
      origin: position,
      moved: false,
    }
    onSelect(node.id)
  }

  // Move the node once the press travels past the slop.
  const handlePointerMove = (e: PointerEvent<HTMLDivElement>) => {
    const d = drag.current
    if (!d) return
    const dx = e.clientX - d.x
    const dy = e.clientY - d.y
    if (!d.moved && Math.hypot(dx, dy) < DRAG_SLOP) return
    d.moved = true
    onMove(node.id, { x: d.origin.x + dx / scale, y: d.origin.y + dy / scale })
  }

  // End the move.
  const handlePointerUp = () => {
    drag.current = null
  }

  return (
    <div
      role="group"
      aria-label={`${node.id}, ${node.kindLabel}`}
      data-flowgraph-node={node.id}
      onPointerDown={handlePointerDown}
      onPointerMove={handlePointerMove}
      onPointerUp={handlePointerUp}
      onPointerCancel={handlePointerUp}
      onDoubleClick={composite ? () => onOpenSubgraph(composite) : undefined}
      className={cn(
        'flowgraph-node bg-background-secondary shadow-menu pointer-events-auto absolute top-0 left-0 flex cursor-grab flex-col rounded-lg border select-none active:cursor-grabbing',
        selected ? 'border-transparent' : 'border-foreground/10',
      )}
      data-selected={selected || undefined}
      data-run-phase={run?.phase}
      style={{
        '--flowgraph-kind': KIND_COLOR[node.kind],
        '--flowgraph-node-x': `${position.x}px`,
        '--flowgraph-node-y': `${position.y}px`,
        '--flowgraph-node-width': `${NODE_WIDTH}px`,
        '--flowgraph-node-height': `${nodeHeight(node)}px`,
        '--flowgraph-body-height': `${bodyHeight(node)}px`,
        '--flowgraph-header-height': `${HEADER_HEIGHT}px`,
        '--flowgraph-row-height': `${ROW_HEIGHT}px`,
        '--flowgraph-port-row-height': `${PORT_ROW_HEIGHT}px`,
        '--flowgraph-pad': `${SECTION_PAD}px`,
      }}
    >
      {run ? <NodeRunBadge run={run} /> : null}
      <NodeHeader node={node} onSelect={onSelect} />
      {node.rows.length > 0 ? (
        <div className="flowgraph-node-body border-foreground/6 flex flex-col border-b px-3">
          {node.rows.map((row) => (
            <NodeRow key={row.kind} row={row} />
          ))}
        </div>
      ) : null}
      <div className="relative flex-1">
        {node.inputs.length === 0 && node.outputs.length === 0 ? (
          <p className="flowgraph-node-empty text-muted-foreground px-3 text-xs">
            No ports
          </p>
        ) : null}
        {node.inputs.map((port, i) => (
          <InputSocket
            key={port.name}
            nodeId={node.id}
            port={port}
            index={i}
            connected={connected.has(`in:${port.name}`)}
            state={inputState(port)}
            onClick={onInputClick}
          />
        ))}
        {node.outputs.map((port, i) => (
          <OutputSocket
            key={port.name}
            nodeId={node.id}
            port={port}
            index={i}
            connected={connected.has(`out:${port.name}`)}
            active={wiringFrom === port.name}
            onPress={onOutputPress}
            onClick={onOutputClick}
          />
        ))}
      </div>
    </div>
  )
}

// NodeRunBadge names the node's phase in the shown run. It sits on the
// card's top edge, outside the laid-out rows, so cables still meet the pins.
function NodeRunBadge({ run }: { run: NodeRun }) {
  return (
    <span className="flowgraph-run-badge bg-background-secondary text-foreground-alt pointer-events-none absolute -top-3 right-3 flex h-5 items-center gap-1 rounded-full border px-2 text-xs font-medium whitespace-nowrap">
      <span aria-hidden className="flowgraph-run-dot size-1.5 rounded-full" />
      {nodePhaseText(run)}
    </span>
  )
}

// NodeHeader is the card's colored title bar. The title is a button so a
// keyboard can select the node.
function NodeHeader({
  node,
  onSelect,
}: {
  node: GraphNode
  onSelect: (nodeId: string) => void
}) {
  return (
    <div className="flowgraph-node-header border-foreground/8 flex shrink-0 items-center gap-2 rounded-t-md border-b px-3">
      <span
        aria-hidden
        className="flowgraph-kind-dot size-2 shrink-0 rounded-full"
      />
      <button
        type="button"
        onClick={() => onSelect(node.id)}
        className="focus-ring text-foreground min-w-0 truncate rounded-sm text-sm font-semibold"
        title={node.id}
      >
        {node.id}
      </button>
      <span className="text-foreground-alt/80 ms-auto shrink-0 truncate text-xs">
        {node.kindLabel}
      </span>
      {nodeStep(node.node)?.keyed ? (
        <span
          className="text-foreground-alt/80 shrink-0 text-xs"
          title="One activation runs per key"
        >
          keyed
        </span>
      ) : null}
    </div>
  )
}

// NodeRow is one fact line in the card body.
function NodeRow({ row }: { row: GraphRow }) {
  switch (row.kind) {
    case 'draft':
      return (
        <div
          className="flowgraph-node-row text-warning flex min-w-0 items-center gap-1.5 text-xs"
          title={row.reason}
        >
          <LuTriangleAlert aria-hidden className="size-3.5 shrink-0" />
          <span className="min-w-0 truncate font-medium">
            Draft, cannot run here
          </span>
        </div>
      )
    case 'subgraph':
      return (
        <div className="flowgraph-node-row flex min-w-0 items-center gap-1.5 text-xs">
          <LuLayers
            aria-hidden
            className="text-muted-foreground size-3.5 shrink-0"
          />
          <span className="text-muted-foreground shrink-0">Subgraph</span>
          <span
            className="text-foreground-alt min-w-0 truncate"
            title={row.key}
          >
            {shortKey(row.key)}
          </span>
        </div>
      )
    case 'object': {
      const status = bindingStatus(row.state)
      const Glyph = row.reads ? LuEye : LuBox
      return (
        <div className="flowgraph-node-row flex min-w-0 items-center gap-1.5 text-xs">
          <Glyph
            aria-hidden
            className="text-muted-foreground size-3.5 shrink-0"
          />
          <span
            className="text-foreground-alt min-w-0 truncate"
            title={row.key}
          >
            {row.key}
          </span>
          {status.tone === 'ok' ? (
            <LuCircleCheck
              role="img"
              aria-label={status.label}
              className="text-success ms-auto size-3.5 shrink-0"
            />
          ) : (
            <span
              className={cn(
                'ms-auto flex shrink-0 items-center gap-1 rounded px-1.5 py-px font-medium',
                BINDING_TONE_CLASS[status.tone],
              )}
            >
              {status.tone === 'error' ? (
                <LuTriangleAlert aria-hidden className="size-3" />
              ) : null}
              {status.label}
            </span>
          )}
        </div>
      )
    }
    case 'placement': {
      const first = row.copies[0]!
      const more = row.copies.length - 1
      const status = worstCopy(row.status)
      const all = row.copies
        .map((c) => `${placementLabel(c.kind)} ${c.objectKey ?? ''}`)
        .join('\n')
      return (
        <div
          className="flowgraph-node-row flex min-w-0 items-center gap-1.5 text-xs"
          title={all}
        >
          <PlacementIcon kind={first.kind} />
          <span className="text-muted-foreground shrink-0">
            {placementLabel(first.kind)}
          </span>
          <span className="text-foreground-alt min-w-0 truncate font-mono tabular-nums">
            {shortKey(first.objectKey ?? '')}
          </span>
          {more > 0 ? (
            <span className="text-muted-foreground shrink-0">+{more}</span>
          ) : null}
          {status ? (
            <span
              className={cn(
                'ms-auto shrink-0 rounded px-1.5 py-px font-medium',
                BINDING_TONE_CLASS[status.tone],
              )}
            >
              {status.label}
            </span>
          ) : null}
        </div>
      )
    }
    case 'waiting':
      return (
        <div
          className="flowgraph-node-row text-warning flex min-w-0 items-center gap-1.5 text-xs"
          title={row.reason}
        >
          <LuHourglass aria-hidden className="size-3.5 shrink-0" />
          <span className="shrink-0 font-medium">Pending</span>
          <span className="min-w-0 truncate">{row.reason}</span>
        </div>
      )
    case 'requires':
      return (
        <div className="flowgraph-node-row flex min-w-0 items-center gap-1.5 text-xs">
          <LuSlidersHorizontal
            aria-hidden
            className="text-muted-foreground size-3.5 shrink-0"
          />
          <span className="text-muted-foreground shrink-0">Needs</span>
          <span className="text-foreground-alt min-w-0 truncate">
            {row.text}
          </span>
        </div>
      )
  }
}

// PlacementIcon is the glyph of a placement kind.
function PlacementIcon({ kind }: { kind: FlowgraphPlacementKind | undefined }) {
  const className = 'text-muted-foreground size-3.5 shrink-0'
  switch (kind) {
    case FlowgraphPlacementKind.ACTOR:
      return <LuBot aria-hidden className={className} />
    case FlowgraphPlacementKind.ACTOR_TEMPLATE:
      return <LuUsers aria-hidden className={className} />
    default:
      return <LuCpu aria-hidden className={className} />
  }
}

// Pin is a socket's round pin: filled when a cable is attached, a ring when
// free, dashed when the node no longer declares the port.
function Pin({
  port,
  connected,
  emphasized,
}: {
  port: GraphPort
  connected: boolean
  emphasized: boolean
}) {
  return (
    <span
      aria-hidden
      data-connected={connected || undefined}
      className={cn(
        'flowgraph-pin block rounded-full border-2 transition-transform duration-150 ease-out',
        port.missing && 'border-dashed',
        emphasized && 'scale-125',
      )}
      style={{ '--flowgraph-pin': portColor(port.typeId) }}
    />
  )
}

// portTitle describes a socket's type and output condition on hover.
function portTitle(port: GraphPort): string {
  if (port.missing) return `${port.name}: not declared by the node now`
  const type = port.typeId ? `${port.name}: ${port.typeId}` : port.name
  return port.condition ? `${type}\nTaken when: ${port.condition}` : type
}

// InputSocket is an input's pin on the left edge with its name. While a
// cable is drawn it becomes a button: a target takes the cable, and a blocked
// input answers with the reason it refuses.
function InputSocket({
  nodeId,
  port,
  index,
  connected,
  state,
  onClick,
}: {
  nodeId: string
  port: GraphPort
  index: number
  connected: boolean
  state: InputSocketState
  onClick: (to: PortRef) => void
}) {
  const pinBox =
    'absolute top-1/2 -left-3 flex size-6 -translate-y-1/2 items-center justify-center'
  return (
    <div
      data-flowgraph-socket
      data-flowgraph-input={
        state.kind !== 'idle' ? `${nodeId}\u0000${port.name}` : undefined
      }
      className={cn(
        'flowgraph-socket absolute left-0 flex w-1/2 items-center ps-4 pe-1 transition-opacity duration-150',
        state.kind === 'blocked' && 'opacity-35',
      )}
      style={{ '--flowgraph-socket-index': String(index) }}
      title={state.kind === 'blocked' ? state.reason : portTitle(port)}
    >
      {state.kind === 'idle' ? (
        <span className={pinBox}>
          <Pin port={port} connected={connected} emphasized={false} />
        </span>
      ) : (
        <button
          type="button"
          aria-label={
            state.kind === 'target'
              ? `Connect to ${nodeId}.${port.name}`
              : state.reason
          }
          aria-disabled={state.kind === 'blocked' || undefined}
          onClick={() => onClick({ nodeId, port: port.name })}
          className={cn(
            pinBox,
            'focus-ring rounded-full',
            state.kind === 'target' ? 'cursor-crosshair' : 'cursor-not-allowed',
          )}
        >
          <span
            className={cn(
              'rounded-full',
              state.kind === 'target' &&
                'ring-foreground/70 ring-2 ring-offset-2 ring-offset-transparent',
            )}
          >
            <Pin
              port={port}
              connected={connected}
              emphasized={state.kind === 'target'}
            />
          </span>
        </button>
      )}
      <span className="text-foreground-alt min-w-0 truncate text-xs">
        {port.name}
      </span>
    </div>
  )
}

// OutputSocket is an output's pin on the right edge with its name. Dragging
// from the pin draws a cable; clicking it starts one to finish by clicking an
// input.
function OutputSocket({
  nodeId,
  port,
  index,
  connected,
  active,
  onPress,
  onClick,
}: {
  nodeId: string
  port: GraphPort
  index: number
  connected: boolean
  active: boolean
  onPress: (event: PointerEvent, from: PortRef, typeId: string) => void
  onClick: (from: PortRef, typeId: string) => void
}) {
  const from = { nodeId, port: port.name }
  return (
    <div
      data-flowgraph-socket
      className="flowgraph-socket absolute right-0 flex w-1/2 items-center justify-end ps-1 pe-4"
      style={{ '--flowgraph-socket-index': String(index) }}
      title={portTitle(port)}
    >
      <span className="text-foreground-alt min-w-0 truncate text-xs">
        {port.name}
      </span>
      <button
        type="button"
        aria-label={`Draw a cable from ${nodeId}.${port.name}`}
        aria-pressed={active}
        disabled={port.missing}
        onPointerDown={(e) => onPress(e, from, port.typeId)}
        onClick={() => onClick(from, port.typeId)}
        className="focus-ring absolute top-1/2 -right-3 flex size-6 -translate-y-1/2 cursor-crosshair items-center justify-center rounded-full disabled:cursor-default"
      >
        <Pin port={port} connected={connected || active} emphasized={active} />
      </button>
    </div>
  )
}
