import { useId } from 'react'
import { LuArrowDown, LuArrowUp } from 'react-icons/lu'

import { useContainerDensity } from '@s4wave/web/hooks/useContainerDensity.js'
import { cn } from '@s4wave/web/style/utils.js'

import type { NameType, RelationGroup } from './object-browser.js'
import { layoutRelationGraph, type GraphNode } from './relation-graph.js'

// RelationGraphProps are the props of RelationGraph.
export interface RelationGraphProps {
  // object is the open object.
  object: { objectKey: string; typeId: string; title: string }
  groups: readonly RelationGroup[]
  nameType: NameType
  // follow opens a related object, absent while following cannot work.
  follow?: (objectKey: string) => void
  // toList shows the relations as a list, where a family lists its members.
  toList: () => void
}

/**
 * RelationGraph draws the open object between what it points to, above, and
 * what points to it, below, sized to its container's width. Each related node
 * names its relation, the object or family it reaches and that object's type
 * and state. An object node follows the relation; a family and the relations
 * past a row open the list.
 */
export function RelationGraph({
  object,
  groups,
  nameType,
  follow,
  toList,
}: RelationGraphProps) {
  const { ref, width, measured } = useContainerDensity()
  const markerId = 'rel-arrow-' + useId().replace(/[^a-zA-Z0-9]/g, '')

  // Lay the graph out at the measured width; nothing draws before it.
  const layout = measured
    ? layoutRelationGraph(object, groups, nameType, width)
    : null

  return (
    <div ref={ref} className="max-w-viewer-table w-full">
      {layout ? (
        <div
          role="group"
          aria-label={'Relations of ' + layout.center.title}
          className="relative h-(--graph-h)"
          style={{ '--graph-h': layout.height + 'px' }}
        >
          <svg
            aria-hidden
            width={layout.width}
            height={layout.height}
            className="absolute inset-0 overflow-visible"
          >
            <defs>
              <marker
                id={markerId}
                viewBox="0 0 10 10"
                refX="9"
                refY="5"
                markerWidth="6"
                markerHeight="6"
                orient="auto-start-reverse"
              >
                <path d="M0 0L10 5L0 10z" className="fill-foreground/45" />
              </marker>
            </defs>
            {layout.related.map((node) => (
              <path
                key={node.id}
                d={edgePath(layout.center, node)}
                className="stroke-foreground/25 fill-none"
                strokeWidth={1}
                markerEnd={'url(#' + markerId + ')'}
              />
            ))}
          </svg>
          <GraphBox node={layout.center} />
          {layout.related.map((node) => (
            <GraphBox
              key={node.id}
              node={node}
              onPress={
                node.kind === 'object'
                  ? follow && (() => follow(node.objectKey ?? ''))
                  : toList
              }
            />
          ))}
        </div>
      ) : null}
    </div>
  )
}

// edgePath routes the edge between the center and a related node through the
// bus halfway between their rows, pointing from the object that holds the
// relation to the one it reaches.
function edgePath(center: GraphNode, node: GraphNode): string {
  const above = node.direction === 'out'
  const nodeEnd = node.y + (above ? 1 : -1) * (node.height / 2)
  const centerEnd = center.y + (above ? -1 : 1) * (center.height / 2)
  const bus = (nodeEnd + centerEnd) / 2
  const path = (x0: number, y0: number, x1: number, y1: number) =>
    `M${x0} ${y0} V${bus} H${x1} V${y1}`
  return above
    ? path(center.x, centerEnd, node.x, nodeEnd)
    : path(node.x, nodeEnd, center.x, centerEnd)
}

// GraphBox is one node: the center as a heading, a related node as a press.
function GraphBox({
  node,
  onPress,
}: {
  node: GraphNode
  onPress?: () => void
}) {
  const style = {
    '--node-x': node.x - node.width / 2 + 'px',
    '--node-y': node.y - node.height / 2 + 'px',
    '--node-w': node.width + 'px',
    '--node-h': node.height + 'px',
  }
  const box =
    'absolute left-(--node-x) top-(--node-y) h-(--node-h) w-(--node-w) flex flex-col justify-center gap-px overflow-hidden rounded-md border px-2.5 text-left'
  if (node.kind === 'center') {
    return (
      <div
        style={style}
        className={cn(box, 'border-brand/60 bg-background-card items-center')}
      >
        <span className="text-foreground w-full truncate text-center text-sm font-medium">
          {node.title}
        </span>
        <span className="text-foreground-alt w-full truncate text-center text-xs">
          {node.detail}
        </span>
      </div>
    )
  }

  const Arrow = node.direction === 'out' ? LuArrowUp : LuArrowDown
  const group = node.kind !== 'object'
  return (
    <button
      type="button"
      style={style}
      disabled={!onPress}
      onClick={onPress}
      aria-label={[
        node.relation,
        node.title,
        node.detail,
        group ? 'show in list' : '',
      ]
        .filter(Boolean)
        .join(', ')}
      className={cn(
        box,
        'bg-background-card border-foreground/12 focus-ring cursor-pointer transition-colors',
        'hover:border-foreground/30 hover:bg-foreground/4 disabled:cursor-default',
        group && 'border-dashed',
      )}
    >
      {node.relation ? (
        <span className="text-foreground-alt flex min-w-0 items-center gap-1 text-xs">
          <Arrow aria-hidden className="size-3 shrink-0" />
          <span className="truncate">{node.relation}</span>
        </span>
      ) : null}
      <span className="text-foreground truncate text-xs font-medium">
        {node.title}
      </span>
      <span className="text-foreground-alt truncate text-xs">
        {node.detail}
      </span>
    </button>
  )
}
