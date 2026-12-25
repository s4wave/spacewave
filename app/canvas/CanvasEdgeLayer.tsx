import { useMemo, useCallback } from 'react'

import { GraphLinkPill, HiddenGraphLinksButton } from './GraphLinkPill.js'
import {
  stubRowHeight,
  type HiddenGraphLinkGroup,
} from './graphLinkViewModel.js'
import type {
  CanvasEdgeData,
  CanvasNodeData,
  EphemeralEdge,
  CanvasCallbacks,
} from './types.js'

// CanvasEdgeLayerProps are the props for CanvasEdgeLayer.
interface CanvasEdgeLayerProps {
  edges: CanvasEdgeData[]
  ephemeralEdges?: EphemeralEdge[]
  // hiddenGroups are the hidden links of the selected nodes.
  hiddenGroups?: HiddenGraphLinkGroup[]
  nodes: Map<string, CanvasNodeData>
  callbacks: CanvasCallbacks
  // readOnly offers focus only: no pin, hide, show or delete.
  readOnly?: boolean
}

// getNodeCenter returns the center coordinates of a node.
function getNodeCenter(node: CanvasNodeData): { cx: number; cy: number } {
  return {
    cx: node.x + node.width / 2,
    cy: node.y + node.height / 2,
  }
}

// bezierPath builds an SVG cubic bezier path from source to target centers.
function bezierPath(sx: number, sy: number, tx: number, ty: number): string {
  const dx = Math.abs(tx - sx) * 0.3
  return `M ${sx} ${sy} C ${sx + dx} ${sy}, ${tx - dx} ${ty}, ${tx} ${ty}`
}

// straightPath builds an SVG straight line path.
function straightPath(sx: number, sy: number, tx: number, ty: number): string {
  return `M ${sx} ${sy} L ${tx} ${ty}`
}

// manualEdgePathID returns an SVG-safe local id for manual edge label paths.
function manualEdgePathID(edgeID: string, index: number): string {
  const safe = edgeID.replace(/[^A-Za-z0-9_-]/g, '-')
  return `canvas-manual-edge-${index}-${safe || 'edge'}`
}

// CanvasEdgeLayer renders SVG edges between nodes.
export function CanvasEdgeLayer({
  edges,
  ephemeralEdges,
  hiddenGroups,
  nodes,
  callbacks,
  readOnly = false,
}: CanvasEdgeLayerProps) {
  const manualEdges = useMemo(() => {
    const result: Array<{
      path: string
      pathID: string
      label?: string
      key: string
    }> = []
    edges.forEach((edge, index) => {
      const source = nodes.get(edge.sourceNodeId)
      const target = nodes.get(edge.targetNodeId)
      if (!source || !target) return

      const s = getNodeCenter(source)
      const t = getNodeCenter(target)
      const path =
        edge.style === 'straight'
          ? straightPath(s.cx, s.cy, t.cx, t.cy)
          : bezierPath(s.cx, s.cy, t.cx, t.cy)

      result.push({
        path,
        pathID: manualEdgePathID(edge.id, index),
        label: edge.label,
        key: edge.id,
      })
    })
    return result
  }, [edges, nodes])

  const ephemeral = useMemo(() => {
    if (!ephemeralEdges) return []
    const result: Array<{
      path: string
      linkedObjectLabel: string
      edge: EphemeralEdge
      key: string
      actionX: number
      actionY: number
      hasTarget: boolean
    }> = []
    // rows counts the labels already placed between each pair of nodes, so
    // several links between the same two stack rather than cover each other.
    const rows = new Map<string, number>()

    for (const edge of ephemeralEdges) {
      const sourceNode = nodes.get(edge.sourceNodeId)
      if (!sourceNode) continue

      const targetNode = edge.targetNodeId ? nodes.get(edge.targetNodeId) : null

      if (targetNode) {
        const s = getNodeCenter(sourceNode)
        const t = getNodeCenter(targetNode)
        const path = bezierPath(s.cx, s.cy, t.cx, t.cy)
        const pair = [edge.sourceNodeId, edge.targetNodeId].sort().join(' ')
        const row = rows.get(pair) ?? 0
        rows.set(pair, row + 1)
        result.push({
          path,
          linkedObjectLabel: edge.linkedObjectLabel,
          edge,
          key: edge.renderKey,
          actionX: (s.cx + t.cx) / 2,
          actionY: (s.cy + t.cy) / 2 + row * stubRowHeight,
          hasTarget: true,
        })
        continue
      }

      if (edge.stubX === undefined || edge.stubY === undefined) continue

      const s = getNodeCenter(sourceNode)
      const path = bezierPath(s.cx, s.cy, edge.stubX, edge.stubY)
      result.push({
        path,
        linkedObjectLabel: edge.linkedObjectLabel,
        edge,
        key: edge.renderKey,
        actionX: edge.stubX,
        actionY: edge.stubY,
        hasTarget: false,
      })
    }
    return result
  }, [ephemeralEdges, nodes])

  const handlePin = useCallback(
    (objectKey: string, x: number, y: number) => {
      callbacks.onPinObject?.(objectKey, x, y)
    },
    [callbacks],
  )

  const handleFocus = useCallback(
    (objectKey: string, nodeId: string) => {
      callbacks.onFocusObject?.(objectKey, nodeId)
    },
    [callbacks],
  )

  const handleHide = useCallback(
    (edge: EphemeralEdge) => {
      callbacks.onHideGraphLink?.(edge)
    },
    [callbacks],
  )

  const handleDelete = useCallback(
    (edge: EphemeralEdge) => {
      callbacks.onDeleteGraphLink?.(edge)
    },
    [callbacks],
  )

  return (
    <svg
      className="canvas-layer-z-index pointer-events-none absolute inset-0 h-full w-full overflow-visible"
      style={{ '--canvas-layer-z-index': 0 }}
    >
      <defs>
        <marker
          id="canvas-arrowhead"
          markerWidth="10"
          markerHeight="7"
          refX="10"
          refY="3.5"
          orient="auto"
        >
          <polygon
            points="0 0, 10 3.5, 0 7"
            className="fill-foreground-alt/40"
          />
        </marker>
        <marker
          id="canvas-arrowhead-dashed"
          markerWidth="10"
          markerHeight="7"
          refX="10"
          refY="3.5"
          orient="auto"
        >
          <polygon
            points="0 0, 10 3.5, 0 7"
            className="fill-foreground-alt/30"
          />
        </marker>
      </defs>

      {manualEdges.map((edge) => (
        <g key={edge.key}>
          <path
            id={edge.pathID}
            d={edge.path}
            fill="none"
            className="stroke-foreground-alt/40"
            strokeWidth={2}
            markerEnd="url(#canvas-arrowhead)"
          />
          {edge.label && (
            <text
              className="fill-foreground-alt/50 text-xs"
              textAnchor="middle"
              dy={-8}
            >
              <textPath href={`#${edge.pathID}`} startOffset="50%">
                {edge.label}
              </textPath>
            </text>
          )}
        </g>
      ))}

      {ephemeral.map((edge) => (
        <g key={edge.key}>
          <path
            d={edge.path}
            fill="none"
            className="stroke-foreground-alt/30"
            strokeWidth={1.5}
            strokeDasharray="6 4"
            markerEnd="url(#canvas-arrowhead-dashed)"
          />
          <foreignObject
            x={edge.actionX - 12}
            y={edge.actionY - 13}
            width={260}
            height={26}
            className="pointer-events-auto"
          >
            <GraphLinkPill
              edge={edge.edge}
              loaded={edge.hasTarget}
              onPrimary={
                edge.hasTarget && edge.edge.targetNodeId
                  ? () =>
                      handleFocus(
                        edge.edge.linkedObjectKey,
                        edge.edge.targetNodeId ?? '',
                      )
                  : readOnly
                    ? undefined
                    : () =>
                        handlePin(
                          edge.edge.linkedObjectKey,
                          edge.actionX,
                          edge.actionY,
                        )
              }
              onHide={readOnly ? undefined : () => handleHide(edge.edge)}
              onDelete={readOnly ? undefined : () => handleDelete(edge.edge)}
            />
          </foreignObject>
        </g>
      ))}

      {!readOnly &&
        hiddenGroups?.map((group) => (
          <foreignObject
            key={group.nodeId}
            x={group.x - 12}
            y={group.y - 13}
            width={260}
            height={26}
            className="pointer-events-auto"
          >
            <HiddenGraphLinksButton
              count={group.links.length}
              onShow={() => callbacks.onShowGraphLinks?.(group.links)}
            />
          </foreignObject>
        ))}
    </svg>
  )
}
