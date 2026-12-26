import { useMemo, useCallback } from 'react'

import { GraphLinkPill, HiddenGraphLinksButton } from './GraphLinkPill.js'
import {
  getNodeCenter,
  linkLabelRect,
  placeGraphLinks,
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

  const ephemeral = useMemo(
    () =>
      placeGraphLinks(ephemeralEdges ?? [], nodes).map((link) => ({
        ...link,
        key: link.edge.renderKey,
        path: bezierPath(link.from.cx, link.from.cy, link.to.cx, link.to.cy),
      })),
    [ephemeralEdges, nodes],
  )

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
            {...linkLabelRect(edge.actionX, edge.actionY)}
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
            {...linkLabelRect(group.x, group.y)}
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
