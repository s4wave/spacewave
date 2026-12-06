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
} from 'react'

import { cn } from '@s4wave/web/style/utils.js'
import {
  computeGridStyle,
  useCanvasViewport,
} from '@s4wave/app/canvas/useCanvasViewport.js'
import { MAX_SCALE, MIN_SCALE, ZOOM_STEPS } from '@s4wave/app/canvas/types.js'

import { FlowgraphCables } from './FlowgraphCables.js'
import { FlowgraphInspector } from './FlowgraphInspector.js'
import { FlowgraphNodeCard } from './FlowgraphNodeCard.js'
import { FlowgraphToolbar } from './FlowgraphToolbar.js'
import {
  initialCanvasState,
  liveSelection,
  liveWiring,
  reduceCanvas,
  type Selection,
  type Wiring,
} from './flowgraphCanvasState.js'
import type { FlowgraphGraph } from './flowgraphGraph.js'
import { graphBounds, layoutGraph, type Point } from './flowgraphLayout.js'
import type { FlowgraphEditor } from './useFlowgraphEditor.js'
import { WIRE_SLOP, useFlowgraphWiring } from './useFlowgraphWiring.js'

// FIT_PADDING is the screen margin Fit view leaves around the graph.
const FIT_PADDING = 64

// FIT_MAX_SCALE keeps Fit view from blowing a small graph up past life size.
const FIT_MAX_SCALE = 1.25

// FlowgraphCanvasProps configures FlowgraphCanvas.
export interface FlowgraphCanvasProps {
  graph: FlowgraphGraph
  editor: FlowgraphEditor
  onNavigate: (keys: string[]) => void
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
  editor,
  onNavigate,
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

  // fitTo frames the given node positions in the container.
  const fitTo = useCallback(
    (at: Map<string, Point>) => {
      const el = containerRef.current
      const bounds = graphBounds(graph, at)
      if (!el || !bounds) return
      const { width, height } = el.getBoundingClientRect()
      if (width <= 0 || height <= 0) return
      const scale = Math.max(
        MIN_SCALE,
        Math.min(
          FIT_MAX_SCALE,
          (width - 2 * FIT_PADDING) / bounds.width,
          (height - 2 * FIT_PADDING) / bounds.height,
        ),
      )
      setViewport({
        x: width / 2 - (bounds.x + bounds.width / 2) * scale,
        y: height / 2 - (bounds.y + bounds.height / 2) * scale,
        scale,
      })
    },
    [graph, setViewport],
  )

  // Frame the graph once, as soon as the canvas has a size and a node.
  const [sized, setSized] = useState(false)
  useEffect(() => {
    const el = containerRef.current
    if (!el || typeof ResizeObserver === 'undefined') return
    const observer = new ResizeObserver(([entry]) => {
      if (entry && entry.contentRect.width > 0) setSized(true)
    })
    observer.observe(el)
    return () => observer.disconnect()
  }, [])
  const fitted = useRef(false)
  useEffect(() => {
    if (fitted.current || !sized || graph.nodes.length === 0) return
    fitted.current = true
    fitTo(positions)
  }, [sized, graph, positions, fitTo])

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
  const moveNode = useCallback(
    (nodeId: string, position: Point) =>
      dispatch({ kind: 'moveNode', nodeId, position }),
    [],
  )

  const { onOutputPress, onOutputClick, onInputClick, inputState } =
    useFlowgraphWiring(graph, wiring, editor, dispatch, toGraph)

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
      if (selection.kind === 'node') void editor.removeNode(selection.nodeId)
      if (selection.kind === 'cable') void editor.disconnect(selection.cableId)
      return
    }
    if (e.key === 'f' || e.key === 'F') fitTo(positions)
  }

  const grid = computeGridStyle(viewport)
  const selectedNodeId = selection.kind === 'node' ? selection.nodeId : null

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
          selectedCableId={
            selection.kind === 'cable' ? selection.cableId : null
          }
          focusNodeId={selectedNodeId}
          wiring={wiring}
          onSelect={(cableId) => select({ kind: 'cable', cableId })}
        />
        {graph.nodes.map((node) => (
          <FlowgraphNodeCard
            key={node.id}
            node={node}
            position={positions.get(node.id)!}
            scale={viewport.scale}
            selected={node.id === selectedNodeId}
            connected={connected.get(node.id) ?? EMPTY}
            wiringFrom={
              wiring.kind === 'wiring' && wiring.from.nodeId === node.id
                ? wiring.from.port
                : null
            }
            inputState={(port) => inputState(node.id, port)}
            onSelect={selectNode}
            onMove={moveNode}
            onOpenSubgraph={(key) => onNavigate([key])}
            onOutputPress={onOutputPress}
            onOutputClick={onOutputClick}
            onInputClick={onInputClick}
          />
        ))}
      </div>
      {graph.nodes.length === 0 ? (
        <p className="text-muted-foreground pointer-events-none absolute inset-0 flex items-center justify-center text-sm">
          No nodes yet. Add nodes with the spacewave flowgraph command.
        </p>
      ) : null}
      {wiring.kind === 'wiring' ? <WiringHint wiring={wiring} /> : null}
      <FlowgraphToolbar
        scale={viewport.scale}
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
          selection={selection}
          editor={editor}
          onNavigate={onNavigate}
          onSelect={select}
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
