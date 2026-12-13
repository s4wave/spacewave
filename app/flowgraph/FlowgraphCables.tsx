import { useState } from 'react'

import type { FlowgraphGraph } from './flowgraphGraph.js'
import type { Wiring } from './flowgraphCanvasState.js'
import { cablePath, socketPoint, type Point } from './flowgraphLayout.js'
import { portColor } from './flowgraphStyle.js'

// FlowgraphCablesProps configures FlowgraphCables.
export interface FlowgraphCablesProps {
  graph: FlowgraphGraph
  positions: Map<string, Point>
  selectedCableId: string | null
  // focusNodeId lights the cables of the selected node.
  focusNodeId: string | null
  wiring: Wiring
  onSelect: (cableId: string) => void
}

/**
 * FlowgraphCables draws every cable as a Bezier from its output pin to its
 * input pin, in its port type's color, and the loose cable being drawn. A
 * wide transparent stroke under each cable takes hover and clicks. The
 * selected cable is brighter and carries dots that run toward its input.
 */
export function FlowgraphCables({
  graph,
  positions,
  selectedCableId,
  focusNodeId,
  wiring,
  onSelect,
}: FlowgraphCablesProps) {
  const [hovered, setHovered] = useState<string | null>(null)
  const loose = looseCable(graph, positions, wiring)

  return (
    <svg
      aria-label="Cables"
      className="absolute top-0 left-0 overflow-visible"
      width={1}
      height={1}
    >
      {graph.cables.map((cable) => {
        const from = socketPoint(graph, positions, cable.from, 'out')
        const to = socketPoint(graph, positions, cable.to, 'in')
        if (!from || !to) return null
        const d = cablePath(from, to)
        const color = portColor(cable.typeId)
        const selected = cable.id === selectedCableId
        const lit =
          selected ||
          hovered === cable.id ||
          cable.from.nodeId === focusNodeId ||
          cable.to.nodeId === focusNodeId
        const label = `Cable ${cable.from.nodeId}.${cable.from.port} to ${cable.to.nodeId}.${cable.to.port}`
        return (
          <g key={cable.id}>
            {selected ? (
              <path
                d={d}
                fill="none"
                stroke={color}
                strokeOpacity={0.22}
                strokeWidth={9}
              />
            ) : null}
            <path
              d={d}
              fill="none"
              stroke={color}
              strokeOpacity={lit ? 1 : 0.7}
              strokeWidth={lit ? 3 : 2}
              strokeLinecap="round"
              strokeDasharray={cable.typeId ? undefined : '6 6'}
              className="flowgraph-cable"
            />
            {selected ? (
              <path
                d={d}
                fill="none"
                stroke="var(--color-background-secondary)"
                strokeOpacity={0.9}
                strokeWidth={2}
                strokeLinecap="round"
                strokeDasharray="1 13"
                className="motion-reduce:hidden"
              >
                <animate
                  attributeName="stroke-dashoffset"
                  from="14"
                  to="0"
                  dur="0.7s"
                  repeatCount="indefinite"
                />
              </path>
            ) : null}
            <path
              d={d}
              role="button"
              tabIndex={0}
              aria-label={label}
              aria-pressed={selected}
              fill="none"
              stroke="transparent"
              strokeWidth={14}
              className="flowgraph-cable-hit cursor-pointer outline-none"
              onPointerEnter={() => setHovered(cable.id)}
              onPointerLeave={() =>
                setHovered((h) => (h === cable.id ? null : h))
              }
              onPointerDown={(e) => e.stopPropagation()}
              onClick={(e) => {
                e.stopPropagation()
                onSelect(cable.id)
              }}
              onFocus={() => onSelect(cable.id)}
            >
              <title>{label}</title>
            </path>
          </g>
        )
      })}
      {loose ? (
        <path
          d={loose.d}
          fill="none"
          stroke={loose.color}
          strokeWidth={2.5}
          strokeLinecap="round"
          strokeDasharray="7 5"
          className="pointer-events-none"
        />
      ) : null}
    </svg>
  )
}

// looseCable is the path of the cable being drawn, from its output pin to
// the pointer, or null when no cable is drawn or the pointer has not moved.
function looseCable(
  graph: FlowgraphGraph,
  positions: Map<string, Point>,
  wiring: Wiring,
): { d: string; color: string } | null {
  if (wiring.kind !== 'wiring' || !wiring.pointer) return null
  const from = socketPoint(graph, positions, wiring.from, 'out')
  if (!from) return null
  return {
    d: cablePath(from, wiring.pointer),
    color: portColor(wiring.typeId),
  }
}
