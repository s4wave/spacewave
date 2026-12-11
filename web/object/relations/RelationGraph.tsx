import { useId } from 'react'
import { LuArrowDown, LuArrowUp, LuMinus, LuPlus } from 'react-icons/lu'

import { useContainerDensity } from '@s4wave/web/hooks/useContainerDensity.js'
import { cn } from '@s4wave/web/style/utils.js'

import type { NameType, RelationGroup } from './relations.js'
import {
  graphNodeCap,
  layoutRelationGraph,
  type GraphNode,
} from './relation-graph.js'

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
  // expanded lists the objects whose relations the person asked to see,
  // whether or not their read arrived.
  expanded?: ReadonlySet<string>
  // expansions maps each expanded object whose read arrived to its relation
  // groups.
  expansions?: ReadonlyMap<string, readonly RelationGroup[]>
  // onToggleExpand expands or collapses a drawn object; absent hides the
  // expand controls.
  onToggleExpand?: (objectKey: string, parentKey: string) => void
}

/**
 * RelationGraph draws the open object between what it points to, above, and
 * what points to it, below, sized to its container's width. Each related node
 * names its relation, the object or family it reaches and that object's type
 * and state. An object node follows the relation; a family and the relations
 * past a row open the list. An object node's expand control draws that
 * object's own relations one row further out, up to graphNodeCap nodes.
 */
export function RelationGraph({
  object,
  groups,
  nameType,
  follow,
  toList,
  expanded,
  expansions,
  onToggleExpand,
}: RelationGraphProps) {
  const { ref, width, measured } = useContainerDensity()
  const markerId = 'rel-arrow-' + useId().replace(/[^a-zA-Z0-9]/g, '')

  // Lay the graph out at the measured width; nothing draws before it.
  const layout = measured
    ? layoutRelationGraph(object, groups, nameType, width, expansions)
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
            {layout.edges.map((edge) => (
              <path
                key={edge.id}
                d={edge.d}
                className={cn(
                  'fill-none',
                  edge.cross ? 'stroke-foreground/20' : 'stroke-foreground/25',
                )}
                strokeWidth={1}
                strokeDasharray={edge.cross ? '3 3' : undefined}
                markerEnd={'url(#' + markerId + ')'}
              />
            ))}
          </svg>
          <GraphBox node={layout.center} />
          {layout.related.map((node) => {
            const key = node.kind === 'object' ? node.objectKey : undefined
            const isExpanded = !!key && !!expanded?.has(key)
            const canExpand =
              !!onToggleExpand && !!key && (isExpanded || !layout.capped)
            return (
              <GraphBox
                key={node.id}
                node={node}
                expandable={canExpand}
                onPress={
                  node.kind === 'object'
                    ? follow && (() => follow(node.objectKey ?? ''))
                    : toList
                }
              />
            )
          })}
          {onToggleExpand
            ? layout.related.map((node) => {
                const key = node.kind === 'object' ? node.objectKey : undefined
                if (!key) return null
                const isExpanded = !!expanded?.has(key)
                if (!isExpanded && layout.capped) return null
                return (
                  <ExpandToggle
                    key={'expand ' + node.id}
                    node={node}
                    expanded={isExpanded}
                    loading={isExpanded && !expansions?.has(key)}
                    onToggle={() =>
                      onToggleExpand(key, node.parentKey ?? object.objectKey)
                    }
                  />
                )
              })
            : null}
        </div>
      ) : null}
      {layout?.capped ? (
        <p role="status" className="text-foreground-alt mt-2 text-xs">
          Showing {graphNodeCap} nodes. Collapse a node to see others.
        </p>
      ) : null}
    </div>
  )
}

// ExpandToggle is an object node's corner control that draws, or hides, that
// object's own relations.
function ExpandToggle({
  node,
  expanded,
  loading,
  onToggle,
}: {
  node: GraphNode
  expanded: boolean
  loading: boolean
  onToggle: () => void
}) {
  const Icon = expanded ? LuMinus : LuPlus
  return (
    <button
      type="button"
      style={{
        '--toggle-x': node.x + node.width / 2 - 22 + 'px',
        '--toggle-y': node.y - node.height / 2 + 4 + 'px',
      }}
      onClick={onToggle}
      aria-expanded={expanded}
      aria-busy={loading || undefined}
      aria-label={(expanded ? 'Collapse ' : 'Expand ') + node.title}
      title={expanded ? 'Hide its relations' : 'Show its relations'}
      className={cn(
        'absolute top-(--toggle-y) left-(--toggle-x) flex size-4.5 items-center justify-center rounded',
        'border-foreground/12 bg-background-card text-foreground-alt focus-ring cursor-pointer border transition-colors',
        'hover:border-foreground/30 hover:text-foreground',
        expanded && 'border-brand/40 text-brand',
        loading && 'animate-pulse',
      )}
    >
      <Icon aria-hidden className="size-3" />
    </button>
  )
}

// GraphBox is one node: the center as a heading, a related node as a press.
function GraphBox({
  node,
  onPress,
  expandable,
}: {
  node: GraphNode
  onPress?: () => void
  expandable?: boolean
}) {
  const box =
    'absolute left-(--node-x) top-(--node-y) h-(--node-h) w-(--node-w) flex flex-col justify-center gap-px overflow-hidden rounded-md border px-2.5 text-left'
  if (node.kind === 'center') {
    return (
      <div
        style={{
          '--node-x': node.x - node.width / 2 + 'px',
          '--node-y': node.y - node.height / 2 + 'px',
          '--node-w': node.width + 'px',
          '--node-h': node.height + 'px',
        }}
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
      style={{
        '--node-x': node.x - node.width / 2 + 'px',
        '--node-y': node.y - node.height / 2 + 'px',
        '--node-w': node.width + 'px',
        '--node-h': node.height + 'px',
      }}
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
        expandable && 'pr-7',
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
