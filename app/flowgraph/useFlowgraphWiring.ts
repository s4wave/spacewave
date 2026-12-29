import {
  useCallback,
  useRef,
  useState,
  type Dispatch,
  type PointerEvent,
} from 'react'

import { toast } from '@s4wave/web/ui/toast.js'

import type { InputSocketState } from './FlowgraphNodeCard.js'
import type { CanvasEvent, Wiring } from './flowgraphCanvasState.js'
import {
  connectProblem,
  type FlowgraphGraph,
  type GraphPort,
  type PortRef,
} from './flowgraphGraph.js'
import type { Point } from './flowgraphLayout.js'
import type { FlowgraphEditor } from './useFlowgraphEditor.js'

// WIRE_SLOP is how far, in screen pixels, a press on an output pin travels
// before it draws a cable instead of counting as a click.
export const WIRE_SLOP = 4

// CLICK_AFTER_DRAG_MS is how long after a drawn cable drops the browser's
// trailing click on the output pin is ignored.
const CLICK_AFTER_DRAG_MS = 300

// FlowgraphWiring is the socket handlers that draw cables.
export interface FlowgraphWiring {
  onOutputPress: (e: PointerEvent, from: PortRef, typeId: string) => void
  onOutputClick: (from: PortRef, typeId: string) => void
  onInputClick: (to: PortRef) => void
  inputState: (nodeId: string, port: GraphPort) => InputSocketState
  wiringError: string | null
  clearWiringError: () => void
}

/**
 * useFlowgraphWiring draws cables two ways: drag from an output pin and
 * drop on an input pin, or click an output pin and then an input pin. An
 * input takes the cable only when connectProblem finds none, which mirrors the
 * backend's check, so every target shown accepts the write. A refused input
 * surfaces the exact port-type mismatch both inline and in a toast.
 *
 * toGraph converts a screen point to graph coordinates for the loose end.
 */
export function useFlowgraphWiring(
  graph: FlowgraphGraph,
  wiring: Wiring,
  editor: FlowgraphEditor,
  dispatch: Dispatch<CanvasEvent>,
  toGraph: (clientX: number, clientY: number) => Point,
): FlowgraphWiring {
  const [wiringError, setWiringError] = useState<string | null>(null)
  const clearWiringError = useCallback(() => setWiringError(null), [])

  // connectTo adds the cable and ends the wiring, or says why the input refuses
  // it and returns false.
  const connectTo = useCallback(
    (from: PortRef, to: PortRef): boolean => {
      const problem = connectProblem(graph, from, to)
      if (problem !== null) {
        setWiringError(problem)
        toast.error(problem)
        return false
      }
      setWiringError(null)
      dispatch({ kind: 'cancel' })
      void editor.connect(from, to)
      return true
    },
    [dispatch, editor, graph],
  )

  // A drag follows the pointer on the window, so it survives leaving the
  // pin, and connects to the input socket under the drop point.
  const suppressClickUntil = useRef(0)
  const onOutputPress = useCallback(
    (e: PointerEvent, from: PortRef, typeId: string) => {
      if (e.button !== 0) return
      e.stopPropagation()
      setWiringError(null)
      const start = { x: e.clientX, y: e.clientY }
      let dragged = false
      const move = (ev: globalThis.PointerEvent) => {
        const point = toGraph(ev.clientX, ev.clientY)
        if (dragged) {
          dispatch({ kind: 'pointer', point })
          return
        }
        if (
          Math.hypot(ev.clientX - start.x, ev.clientY - start.y) < WIRE_SLOP
        ) {
          return
        }
        dragged = true
        dispatch({ kind: 'startWiring', from, typeId, pointer: point })
      }
      const end = (ev: globalThis.PointerEvent) => {
        window.removeEventListener('pointermove', move)
        window.removeEventListener('pointerup', end)
        window.removeEventListener('pointercancel', end)
        if (!dragged) return
        suppressClickUntil.current = performance.now() + CLICK_AFTER_DRAG_MS
        const to =
          ev.type === 'pointerup' ? inputAt(ev.clientX, ev.clientY) : null
        if (!to || !connectTo(from, to)) dispatch({ kind: 'cancel' })
      }
      window.addEventListener('pointermove', move)
      window.addEventListener('pointerup', end)
      window.addEventListener('pointercancel', end)
    },
    [connectTo, dispatch, toGraph],
  )

  // A click arms the output, and a second click on it disarms it.
  const onOutputClick = useCallback(
    (from: PortRef, typeId: string) => {
      if (performance.now() < suppressClickUntil.current) return
      setWiringError(null)
      const same =
        wiring.kind === 'wiring' &&
        wiring.from.nodeId === from.nodeId &&
        wiring.from.port === from.port
      if (same) dispatch({ kind: 'cancel' })
      else dispatch({ kind: 'startWiring', from, typeId, pointer: null })
    },
    [dispatch, wiring],
  )

  const onInputClick = useCallback(
    (to: PortRef) => {
      if (wiring.kind === 'wiring') connectTo(wiring.from, to)
    },
    [connectTo, wiring],
  )

  const inputState = useCallback(
    (nodeId: string, port: GraphPort): InputSocketState => {
      if (wiring.kind !== 'wiring') return { kind: 'idle' }
      const to = { nodeId, port: port.name }
      const reason = connectProblem(graph, wiring.from, to)
      return reason === null ? { kind: 'target' } : { kind: 'blocked', reason }
    },
    [graph, wiring],
  )

  return {
    onOutputPress,
    onOutputClick,
    onInputClick,
    inputState,
    wiringError,
    clearWiringError,
  }
}

// inputAt returns the input socket under a screen point while a cable is drawn.
function inputAt(clientX: number, clientY: number): PortRef | null {
  const el = document.elementFromPoint?.(clientX, clientY)
  const value = el
    ?.closest('[data-flowgraph-input]')
    ?.getAttribute('data-flowgraph-input')
  if (!value) return null
  const [nodeId, port] = value.split('\u0000')
  return nodeId && port !== undefined ? { nodeId, port } : null
}
