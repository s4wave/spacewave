import {
  useCallback,
  useEffect,
  useMemo,
  useReducer,
  useRef,
  useState,
  type KeyboardEvent,
  type MouseEvent,
  type PointerEvent,
  type RefObject,
} from 'react'

import { LuCirclePlus } from 'react-icons/lu'

import type { Resource } from '@aptre/bldr-sdk/hooks/useResource.js'
import type { ReopenedEvidence } from '@s4wave/sdk/flowgraph/evidence.js'
import type {
  FlowgraphRun,
  FlowgraphSnapshot,
} from '@s4wave/sdk/flowgraph/flowgraph.pb.js'
import {
  classifyNodeOwnership,
  type BrokenConnectionRecord,
} from '@s4wave/sdk/flowgraph/ownership.js'
import type { AttemptArtifact } from '@s4wave/sdk/flowgraph/script.js'
import type { IWorldState } from '@s4wave/sdk/world/world-state.js'
import { cn } from '@s4wave/web/style/utils.js'
import {
  computeGridStyle,
  useCanvasViewport,
} from '@s4wave/app/canvas/useCanvasViewport.js'
import { MAX_SCALE, MIN_SCALE, ZOOM_STEPS } from '@s4wave/app/canvas/types.js'

import { FlowgraphAddNode, FlowgraphStart } from './FlowgraphAddNode.js'
import type { CableValues } from './FlowgraphCableValue.js'
import { FlowgraphCables } from './FlowgraphCables.js'
import { FlowgraphInspector } from './FlowgraphInspector.js'
import {
  FlowgraphNodeCard,
  type InputSocketState,
} from './FlowgraphNodeCard.js'
import { FlowgraphToolbar } from './FlowgraphToolbar.js'
import {
  initialCanvasState,
  liveSelection,
  liveWiring,
  reduceCanvas,
  type Selection,
  type Wiring,
} from './flowgraphCanvasState.js'
import type { FlowgraphGraph, GraphPort, PortRef } from './flowgraphGraph.js'
import type { PinnedPortTarget } from './flowgraphPath.js'
import { layoutGraph, type Point } from './flowgraphLayout.js'
import type { NodeRun } from './flowgraphRuns.js'
import type { FlowgraphEditor } from './useFlowgraphEditor.js'
import { useFitView } from './useFitView.js'
import { WIRE_SLOP, useFlowgraphWiring } from './useFlowgraphWiring.js'

// FlowgraphCanvasProps configures FlowgraphCanvas.
export interface FlowgraphCanvasProps {
  graph: FlowgraphGraph
  // revision is the graph revision graph was built from.
  revision: bigint
  world: Resource<IWorldState>
  editor: FlowgraphEditor
  // runKey is the shown run, or null when the canvas shows no run.
  runKey: string | null
  values: CableValues | null
  // focusNodeId is the node a link into the graph selects, or null.
  focusNodeId: string | null
  // focusPort is a pinned node+port+revision link target, or null.
  focusPort?: PinnedPortTarget | null
  // nodeRuns is each node's part in the shown run, or null when the canvas
  // shows no run.
  nodeRuns: ReadonlyMap<string, NodeRun> | null
  onNavigate: (keys: string[]) => void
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
 * FlowgraphCanvas is the patch bay: a pannable, zoomable dot grid holding
 * the Flowgraph's nodes, laid out left to right along their cables. Drag
 * the background, the middle button, or Space with any button to pan, and
 * the wheel to zoom. Drag a node to move it, and drag from an output pin to
 * an input pin of the same type to add a cable. Selecting a node or cable
 * opens the inspector; Delete removes it and Escape clears it.
 */
export function FlowgraphCanvas({
  graph,
  revision,
  world,
  editor,
  runKey,
  values,
  focusNodeId,
  focusPort = null,
  nodeRuns,
  onNavigate,
  flowgraphKey,
  snapshot,
  brokenConnections,
  shownRun,
  reopenedEvidence,
  attemptArtifacts,
}: FlowgraphCanvasProps) {
  const [state, dispatch] = useReducer(reduceCanvas, initialCanvasState)
  const selection = liveSelection(state.selection, graph)
  const wiring = liveWiring(state.wiring, graph)
  const [spaceHeld, setSpaceHeld] = useState(false)

  // Place each node where a person moved it, else where the layout puts it.
  const auto = useMemo(() => layoutGraph(graph), [graph])
  const positions = useMemo(() => {
    const merged = new Map<string, Point>()
    for (const n of graph.nodes) {
      merged.set(n.id, state.moved.get(n.id) ?? auto.get(n.id)!)
    }
    return merged
  }, [graph, auto, state.moved])

  // Index which sockets carry a cable, for filled pins.
  const connected = useMemo(() => {
    const m = new Map<string, Set<string>>()
    const add = (nodeId: string, key: string) => {
      const s = m.get(nodeId) ?? new Set<string>()
      s.add(key)
      m.set(nodeId, s)
    }
    for (const c of graph.cables) {
      add(c.from.nodeId, `out:${c.from.port}`)
      add(c.to.nodeId, `in:${c.to.port}`)
    }
    return m
  }, [graph])

  const containerRef = useRef<HTMLDivElement | null>(null)
  const {
    viewport,
    setViewport,
    gestureLayerRef,
    transformLayerRef,
    gridLayerRef,
  } = useCanvasViewport({ containerRef })

  const fitTo = useFitView({
    containerRef,
    graph,
    positions,
    viewport,
    setViewport,
  })

  // zoomTo sets the zoom about the canvas center.
  const zoomTo = useCallback(
    (scale: number) => {
      const el = containerRef.current
      if (!el) return
      const { width, height } = el.getBoundingClientRect()
      const s = Math.min(MAX_SCALE, Math.max(MIN_SCALE, scale))
      const cx = (width / 2 - viewport.x) / viewport.scale
      const cy = (height / 2 - viewport.y) / viewport.scale
      setViewport({ x: width / 2 - cx * s, y: height / 2 - cy * s, scale: s })
    },
    [setViewport, viewport],
  )
  const zoomIn = () =>
    zoomTo(ZOOM_STEPS.find((s) => s > viewport.scale + 1e-3) ?? MAX_SCALE)
  const zoomOut = () =>
    zoomTo(
      [...ZOOM_STEPS].reverse().find((s) => s < viewport.scale - 1e-3) ??
        MIN_SCALE,
    )

  // toGraph converts a screen point to graph coordinates.
  const toGraph = useCallback(
    (clientX: number, clientY: number): Point => {
      const r = transformLayerRef.current?.getBoundingClientRect()
      return {
        x: (clientX - (r?.left ?? 0)) / viewport.scale,
        y: (clientY - (r?.top ?? 0)) / viewport.scale,
      }
    },
    [transformLayerRef, viewport.scale],
  )

  const select = useCallback(
    (next: Selection) => dispatch({ kind: 'select', selection: next }),
    [],
  )
  const selectNode = useCallback(
    (nodeId: string) => select({ kind: 'node', nodeId }),
    [select],
  )

  // Select the pinned node+port or node a link names, once it is known.
  useEffect(() => {
    if (focusPort) {
      select({
        kind: 'port',
        nodeId: focusPort.nodeId,
        port: focusPort.port,
        revision: focusPort.revision,
      })
    } else if (focusNodeId) {
      selectNode(focusNodeId)
    }
  }, [focusNodeId, focusPort, select, selectNode])
  const moveNode = useCallback(
    (nodeId: string, position: Point) =>
      dispatch({ kind: 'moveNode', nodeId, position }),
    [],
  )

  const {
    onOutputPress,
    onOutputClick,
    onInputClick,
    inputState,
    wiringError,
  } = useFlowgraphWiring(graph, wiring, editor, dispatch, toGraph)

  // A click on the background, not the end of a pan, cancels the wiring
  // or clears the selection.
  const pressAt = useRef<Point | null>(null)
  const onCanvasPointerDown = (e: PointerEvent) => {
    pressAt.current =
      e.target === gestureLayerRef.current
        ? { x: e.clientX, y: e.clientY }
        : null
  }
  const onCanvasClick = (e: MouseEvent) => {
    const p = pressAt.current
    pressAt.current = null
    if (!p || e.target !== gestureLayerRef.current) return
    if (Math.hypot(e.clientX - p.x, e.clientY - p.y) > WIRE_SLOP) return
    dispatch({ kind: 'cancel' })
  }

  // Keys: Escape cancels, Delete removes the selection, F fits, Space pans.
  const onKeyDown = (e: KeyboardEvent<HTMLDivElement>) => {
    const onCanvas = e.target === e.currentTarget
    if (e.key === 'Escape') {
      dispatch({ kind: 'cancel' })
      return
    }
    if (e.key === ' ' && onCanvas) {
      e.preventDefault()
      setSpaceHeld(true)
      return
    }
    const typing = (e.target as Element).closest(
      'input, textarea, [contenteditable="true"]',
    )
    if (typing) return
    if ((e.key === 'Delete' || e.key === 'Backspace') && !editor.busy) {
      if (
        selection.kind === 'node' &&
        canRemoveSelectedNode(graph, selection.nodeId)
      ) {
        void editor.removeNode(selection.nodeId)
      }
      if (selection.kind === 'cable') void editor.disconnect(selection.cableId)
      return
    }
    if (e.key === 'f' || e.key === 'F') fitTo(positions)
  }

  const grid = computeGridStyle(viewport)
  const selectedNodeId =
    selection.kind === 'node' || selection.kind === 'port'
      ? selection.nodeId
      : null

  return (
    <div
      ref={containerRef}
      tabIndex={0}
      aria-label="Flowgraph canvas"
      role="application"
      onKeyDown={onKeyDown}
      onPointerDown={onCanvasPointerDown}
      onClick={onCanvasClick}
      onKeyUp={(e) => e.key === ' ' && setSpaceHeld(false)}
      onBlur={() => setSpaceHeld(false)}
      onMouseDown={(e) => e.button === 1 && e.preventDefault()}
      onPointerMove={
        wiring.kind === 'wiring'
          ? (e) =>
              dispatch({
                kind: 'pointer',
                point: toGraph(e.clientX, e.clientY),
              })
          : undefined
      }
      className={cn(
        'bg-background-canvas relative min-h-0 flex-1 touch-none overflow-hidden outline-none select-none',
        spaceHeld && 'cursor-grab',
        wiring.kind === 'wiring' && 'cursor-crosshair',
      )}
    >
      <div
        ref={gridLayerRef}
        aria-hidden
        className="canvas-grid pointer-events-none absolute inset-0"
        style={{
          '--canvas-grid-color': grid.backgroundColor,
          '--canvas-grid-image': grid.backgroundImage,
          '--canvas-grid-size': grid.backgroundSize,
          '--canvas-grid-position': grid.backgroundPosition,
          '--canvas-grid-opacity': grid.opacity,
        }}
      />
      <div
        ref={gestureLayerRef}
        className="absolute inset-0 cursor-default touch-none active:cursor-grabbing"
      />
      <FlowgraphCanvasStage
        transformLayerRef={transformLayerRef}
        spaceHeld={spaceHeld}
        viewport={viewport}
        graph={graph}
        positions={positions}
        selection={selection}
        selectedNodeId={selectedNodeId}
        wiring={wiring}
        nodeRuns={nodeRuns}
        connected={connected}
        inputState={inputState}
        onSelect={select}
        onSelectNode={selectNode}
        onMoveNode={moveNode}
        onNavigate={onNavigate}
        onOutputPress={onOutputPress}
        onOutputClick={onOutputClick}
        onInputClick={onInputClick}
      />
      {graph.nodes.length === 0 ? (
        <FlowgraphStart graph={graph} editor={editor} onAdded={selectNode} />
      ) : null}
      {wiring.kind === 'wiring' ? <WiringHint wiring={wiring} /> : null}
      <WiringErrorNotice message={wiringError} />
      <FlowgraphToolbar
        scale={viewport.scale}
        addNode={
          <FlowgraphAddNode graph={graph} editor={editor} onAdded={selectNode}>
            <button
              type="button"
              className="focus-ring text-foreground-alt hover:bg-foreground/8 hover:text-foreground flex h-7 items-center gap-1.5 rounded px-2 text-xs font-medium transition-colors"
            >
              <LuCirclePlus aria-hidden className="size-3.5" />
              Add node
            </button>
          </FlowgraphAddNode>
        }
        onZoomIn={zoomIn}
        onZoomOut={zoomOut}
        onZoomReset={() => zoomTo(1)}
        onFit={() => fitTo(positions)}
        onTidy={() => {
          dispatch({ kind: 'resetLayout' })
          fitTo(auto)
        }}
      />
      {selection.kind !== 'none' ? (
        <FlowgraphInspector
          graph={graph}
          revision={revision}
          world={world}
          selection={selection}
          editor={editor}
          runKey={runKey}
          values={values}
          nodeRuns={nodeRuns}
          onNavigate={onNavigate}
          onSelect={select}
          flowgraphKey={flowgraphKey}
          snapshot={snapshot}
          brokenConnections={brokenConnections}
          shownRun={shownRun}
          reopenedEvidence={reopenedEvidence}
          attemptArtifacts={attemptArtifacts}
        />
      ) : null}
    </div>
  )
}

// EMPTY is the shared socket set of a node without cables.
const EMPTY: ReadonlySet<string> = new Set()

// WiringHint tells a person drawing a cable where it can go.
function WiringHint({
  wiring,
}: {
  wiring: Extract<Wiring, { kind: 'wiring' }>
}) {
  return (
    <p
      role="status"
      className="bg-background-panel border-foreground/10 text-foreground-alt shadow-menu pointer-events-none absolute top-3 left-1/2 -translate-x-1/2 rounded-md border px-3 py-1.5 text-xs"
    >
      Connect {wiring.from.nodeId}.{wiring.from.port} to a matching{' '}
      {wiring.typeId || 'untyped'} input. Esc cancels.
    </p>
  )
}

// canRemoveSelectedNode returns false for controller-managed nodes.
function canRemoveSelectedNode(graph: FlowgraphGraph, nodeId: string): boolean {
  const target = graph.byId.get(nodeId)
  return !target || !classifyNodeOwnership(target.id, target.node).managed
}

// WiringErrorNotice displays an inline mismatch diagnostic when an incompatible port drop fails.
function WiringErrorNotice({ message }: { message: string | null }) {
  if (!message) return null
  return (
    <p
      role="alert"
      className="bg-background-panel border-destructive/40 text-error-text shadow-menu pointer-events-none absolute top-12 left-1/2 -translate-x-1/2 rounded-md border px-3 py-1.5 text-xs"
    >
      {message}
    </p>
  )
}

// FlowgraphCanvasStage renders the transformed cables and node cards layer.
function FlowgraphCanvasStage({
  transformLayerRef,
  spaceHeld,
  viewport,
  graph,
  positions,
  selection,
  selectedNodeId,
  wiring,
  nodeRuns,
  connected,
  inputState,
  onSelect,
  onSelectNode,
  onMoveNode,
  onNavigate,
  onOutputPress,
  onOutputClick,
  onInputClick,
}: {
  transformLayerRef: RefObject<HTMLDivElement | null>
  spaceHeld: boolean
  viewport: { x: number; y: number; scale: number }
  graph: FlowgraphGraph
  positions: Map<string, Point>
  selection: Selection
  selectedNodeId: string | null
  wiring: Wiring
  nodeRuns: ReadonlyMap<string, NodeRun> | null
  connected: ReadonlyMap<string, Set<string>>
  inputState: (nodeId: string, port: GraphPort) => InputSocketState
  onSelect: (selection: Selection) => void
  onSelectNode: (nodeId: string) => void
  onMoveNode: (nodeId: string, position: Point) => void
  onNavigate: (keys: string[]) => void
  onOutputPress: (e: PointerEvent, from: PortRef, typeId: string) => void
  onOutputClick: (from: PortRef, typeId: string) => void
  onInputClick: (to: PortRef) => void
}) {
  return (
    <div
      ref={transformLayerRef}
      className={cn(
        'canvas-transform pointer-events-none',
        spaceHeld && '[&_*]:pointer-events-none!',
      )}
      style={{
        '--canvas-transform': `translate3d(${viewport.x}px, ${viewport.y}px, 0) scale(${viewport.scale})`,
        '--canvas-transform-origin': '0 0',
      }}
    >
      <FlowgraphCables
        graph={graph}
        positions={positions}
        selectedCableId={selection.kind === 'cable' ? selection.cableId : null}
        focusNodeId={selectedNodeId}
        wiring={wiring}
        onSelect={(cableId) => onSelect({ kind: 'cable', cableId })}
      />
      {graph.nodes.map((node) => (
        <FlowgraphNodeCard
          key={node.id}
          node={node}
          position={positions.get(node.id)!}
          scale={viewport.scale}
          selected={node.id === selectedNodeId}
          run={nodeRuns?.get(node.id) ?? null}
          connected={connected.get(node.id) ?? EMPTY}
          wiringFrom={
            wiring.kind === 'wiring' && wiring.from.nodeId === node.id
              ? wiring.from.port
              : null
          }
          inputState={(port) => inputState(node.id, port)}
          onSelect={onSelectNode}
          onMove={onMoveNode}
          onOpenSubgraph={(key) => onNavigate([key])}
          onOutputPress={onOutputPress}
          onOutputClick={onOutputClick}
          onInputClick={onInputClick}
        />
      ))}
    </div>
  )
}
