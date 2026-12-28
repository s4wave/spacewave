import { DeviceCapabilityState } from '@s4wave/sdk/device/device.pb.js'
import {
  FlowgraphBindingState,
  FlowgraphPlacementKind,
  type FlowgraphPlacementStatus,
} from '@s4wave/sdk/flowgraph/flowgraph.pb.js'

import type { GraphNodeKind } from './flowgraphGraph.js'

// KIND_COLOR is the header hue of each node kind, so a glance at the patch
// bay tells Steps from standing services, sources and sinks.
export const KIND_COLOR: Record<GraphNodeKind, string> = {
  step: 'var(--color-violet)',
  composite: 'oklch(0.76 0.1 225)',
  source: 'var(--color-warning)',
  sink: 'oklch(0.8 0.12 160)',
  standing: 'var(--color-brand)',
}

// PORT_TYPE_COLOR colors the sockets and cables of the common port types.
const PORT_TYPE_COLOR: Record<string, string> = {
  activation: 'oklch(0.84 0.12 88)',
  stream: 'oklch(0.76 0.12 235)',
  state: 'oklch(0.8 0.14 155)',
  document: 'oklch(0.8 0.08 40)',
}

// PORT_TYPE_FALLBACK colors other port types by a stable hash of the type.
const PORT_TYPE_FALLBACK = [
  'oklch(0.76 0.13 300)',
  'oklch(0.8 0.1 190)',
  'oklch(0.78 0.12 15)',
  'oklch(0.82 0.11 125)',
  'oklch(0.78 0.11 260)',
]

// MISSING_PORT_COLOR is the socket of a port the node does not declare now.
const MISSING_PORT_COLOR = 'oklch(0.6 0 0)'

// portColor returns the socket and cable color of a port type. Ports of one
// type share a color, so matching colors show which sockets may connect.
export function portColor(typeId: string): string {
  if (!typeId) return MISSING_PORT_COLOR
  const known = PORT_TYPE_COLOR[typeId]
  if (known) return known
  if (typeId.startsWith('track/')) return PORT_TYPE_FALLBACK[0]!
  let h = 0
  for (let i = 0; i < typeId.length; i++)
    h = (h * 31 + typeId.charCodeAt(i)) | 0
  return PORT_TYPE_FALLBACK[Math.abs(h) % PORT_TYPE_FALLBACK.length]!
}

// shortKey is the readable tail of an object key: the last segment, with a
// long hex ID cut to eight characters, such as 454c48a3.
export function shortKey(key: string): string {
  const tail = key.split('/').filter(Boolean).pop() ?? key
  return /^[0-9a-f]{16,}$/i.test(tail) ? tail.slice(0, 8) : tail
}

// placementLabel names a placement kind for people.
export function placementLabel(
  kind: FlowgraphPlacementKind | undefined,
): string {
  switch (kind) {
    case FlowgraphPlacementKind.DEVICE:
      return 'Device'
    case FlowgraphPlacementKind.ACTOR:
      return 'Actor'
    case FlowgraphPlacementKind.ACTOR_TEMPLATE:
      return 'Actor template'
    default:
      return 'Placement'
  }
}

// BindingTone is how loudly a binding or placement state shows.
export type BindingTone = 'ok' | 'error' | 'warn' | 'quiet'

// bindingStatus is the label and tone of a bound object's state.
export function bindingStatus(state: FlowgraphBindingState | null): {
  label: string
  tone: BindingTone
} {
  switch (state) {
    case FlowgraphBindingState.BOUND:
      return { label: 'Bound', tone: 'ok' }
    case FlowgraphBindingState.UNAVAILABLE:
      return { label: 'Unavailable', tone: 'error' }
    case FlowgraphBindingState.UNREGISTERED:
      return { label: 'Unregistered type', tone: 'warn' }
    default:
      return { label: 'Not bound', tone: 'quiet' }
  }
}

// copyStatus is the label and tone of a node's state on one Device.
export function copyStatus(state: DeviceCapabilityState | undefined): {
  label: string
  tone: BindingTone
} {
  switch (state) {
    case DeviceCapabilityState.ACTIVE:
      return { label: 'Running', tone: 'ok' }
    case DeviceCapabilityState.AVAILABLE:
      return { label: 'Ready', tone: 'ok' }
    case DeviceCapabilityState.REJECTED:
      return { label: 'Refused', tone: 'error' }
    case DeviceCapabilityState.DISABLED:
    case DeviceCapabilityState.GRANT_BLOCKED:
      return { label: 'Blocked', tone: 'warn' }
    case DeviceCapabilityState.DECLARED:
      return { label: 'Starting', tone: 'quiet' }
    default:
      return { label: 'Pending', tone: 'quiet' }
  }
}

// TONE_ORDER ranks tones from the one a person must act on.
const TONE_ORDER: BindingTone[] = ['error', 'warn', 'quiet', 'ok']

// worstCopy is the status of a node's worst copy, or null when no Device
// reports on the node.
export function worstCopy(status: FlowgraphPlacementStatus | null) {
  const statuses = (status?.copies ?? []).map((copy) => copyStatus(copy.state))
  statuses.sort(
    (a, b) => TONE_ORDER.indexOf(a.tone) - TONE_ORDER.indexOf(b.tone),
  )
  return statuses[0] ?? null
}

// BINDING_TONE_CLASS styles a status pill by tone.
export const BINDING_TONE_CLASS: Record<BindingTone, string> = {
  ok: 'text-success',
  error: 'bg-error-bg text-error-text border-error-border border',
  warn: 'bg-warning/10 text-warning border-warning/25 border',
  quiet: 'text-muted-foreground',
}
