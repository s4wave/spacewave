import type { FlowgraphGraph, PortRef } from './flowgraphGraph.js'
import type { Point } from './flowgraphLayout.js'

// Selection is what the inspector describes. A pinned port selection preserves
// its original nodeId, port, and optional revision even if a newer graph
// revision replaced that node, rather than silently jumping to a replacement.
export type Selection =
  | { kind: 'none' }
  | { kind: 'node'; nodeId: string }
  | { kind: 'port'; nodeId: string; port: string; revision?: bigint }
  | { kind: 'cable'; cableId: string }

// Wiring is the cable being drawn from an output socket. pointer is the
// loose end in graph coordinates, null until the pointer moves.
export type Wiring =
  | { kind: 'idle' }
  | { kind: 'wiring'; from: PortRef; typeId: string; pointer: Point | null }

/**
 * CanvasState is the patch bay's interaction state. moved holds the
 * positions a person dragged nodes to; every other node takes its automatic
 * layout position, so a live update that adds a node lays it out without
 * moving the nodes a person placed.
 */
export interface CanvasState {
  selection: Selection
  wiring: Wiring
  moved: ReadonlyMap<string, Point>
}

// CanvasEvent moves the CanvasState.
export type CanvasEvent =
  | { kind: 'select'; selection: Selection }
  | {
      kind: 'startWiring'
      from: PortRef
      typeId: string
      pointer: Point | null
    }
  | { kind: 'pointer'; point: Point }
  | { kind: 'cancel' }
  | { kind: 'moveNode'; nodeId: string; position: Point }
  | { kind: 'resetLayout' }

// initialCanvasState is the state of a freshly opened patch bay.
export const initialCanvasState: CanvasState = {
  selection: { kind: 'none' },
  wiring: { kind: 'idle' },
  moved: new Map(),
}

// reduceCanvas applies one event to the patch bay state.
export function reduceCanvas(
  state: CanvasState,
  event: CanvasEvent,
): CanvasState {
  switch (event.kind) {
    case 'select':
      return { ...state, selection: event.selection, wiring: { kind: 'idle' } }
    case 'startWiring':
      return {
        ...state,
        wiring: {
          kind: 'wiring',
          from: event.from,
          typeId: event.typeId,
          pointer: event.pointer,
        },
      }
    case 'pointer':
      if (state.wiring.kind !== 'wiring') return state
      return { ...state, wiring: { ...state.wiring, pointer: event.point } }
    case 'cancel':
      if (state.wiring.kind === 'wiring') {
        return { ...state, wiring: { kind: 'idle' } }
      }
      return { ...state, selection: { kind: 'none' } }
    case 'moveNode': {
      const moved = new Map(state.moved)
      moved.set(event.nodeId, event.position)
      return { ...state, moved }
    }
    case 'resetLayout':
      return { ...state, moved: new Map() }
  }
}

/**
 * liveSelection is the selection as the current graph sees it. A node or
 * cable another writer removed reads as nothing selected, so the inspector
 * never offers actions on something gone. A pinned port selection stays pinned
 * to its original node and port rather than silently jumping to a replacement.
 */
export function liveSelection(
  selection: Selection,
  graph: FlowgraphGraph,
): Selection {
  switch (selection.kind) {
    case 'none':
      return selection
    case 'node':
      return graph.byId.has(selection.nodeId) ? selection : { kind: 'none' }
    case 'port':
      return selection
    case 'cable':
      return graph.cables.some((c) => c.id === selection.cableId)
        ? selection
        : { kind: 'none' }
  }
}

/**
 * liveWiring is the wiring as the current graph sees it. A source port that
 * disappeared ends the wiring.
 */
export function liveWiring(wiring: Wiring, graph: FlowgraphGraph): Wiring {
  if (wiring.kind !== 'wiring') return wiring
  const node = graph.byId.get(wiring.from.nodeId)
  const port = node?.outputs.find((p) => p.name === wiring.from.port)
  return port && !port.missing ? wiring : { kind: 'idle' }
}
