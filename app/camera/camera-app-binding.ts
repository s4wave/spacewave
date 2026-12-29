import {
  flowgraphEventRoute,
  type FlowgraphEventRef,
} from '@s4wave/sdk/flowgraph/event-target.js'

/** FlowgraphSlotTarget maps one viewer control slot to a node and output port. */
export interface FlowgraphSlotTarget {
  flowgraphKey: string
  nodeId: string
  port: string
}

/** CameraAppBindingState tracks live app slot bindings separately from recorded event history. */
export interface CameraAppBindingState {
  // slots maps viewer roles (such as "detector") to their current Flowgraph node/port.
  slots: Record<string, FlowgraphSlotTarget>
  // events stores recorded camera events with immutable provenance from when each occurred.
  events: FlowgraphEventRef[]
  // selectedEventId is the currently inspected historical event, if any.
  selectedEventId: string | null
}

/** CameraAppBindingAction updates live bindings or selects/records immutable camera events. */
export type CameraAppBindingAction =
  | { type: 'replaceSlot'; slot: string; target: FlowgraphSlotTarget }
  | { type: 'recordEvent'; event: FlowgraphEventRef }
  | { type: 'selectEvent'; eventId: string | null }

/**
 * reduceCameraAppBinding updates viewer app bindings without mutating any
 * previously recorded event's pinned graph revision, node ID, or port.
 */
export function reduceCameraAppBinding(
  state: CameraAppBindingState,
  action: CameraAppBindingAction,
): CameraAppBindingState {
  switch (action.type) {
    case 'replaceSlot':
      return {
        ...state,
        slots: {
          ...state.slots,
          [action.slot]: action.target,
        },
      }
    case 'recordEvent':
      return {
        ...state,
        events: [...state.events, action.event],
      }
    case 'selectEvent':
      return {
        ...state,
        selectedEventId: action.eventId,
      }
  }
}

/**
 * resolveCameraEventRoute returns the pinned Flowgraph route for a historical
 * camera event. Replacing the live detector slot never changes the route of an
 * earlier event, so reopening it selects the original node and port.
 */
export function resolveCameraEventRoute(
  state: CameraAppBindingState,
  eventId: string,
): string | null {
  const event = state.events.find((e) => e.eventId === eventId)
  return event ? flowgraphEventRoute(event) : null
}
