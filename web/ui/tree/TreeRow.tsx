import { memo, use, useCallback } from 'react'
import { LuChevronDown, LuChevronRight } from 'react-icons/lu'
import { cn } from '@s4wave/web/style/utils.js'
import { isExpandable, TreeNode } from './TreeNode.js'
import { TreeDispatchContext } from './TreeState.js'

export interface TreeRowProps<T = void> {
  node: TreeNode<T>
  // level is the depth of the node, zero at the root.
  level: number
  // index is the position of the row among the visible rows.
  index: number
  isSelected: boolean
  isFocused: boolean
  isExpanded: boolean
  // actionSlots is the icon count of the widest visible row. Every row
  // reserves that action column, so details end on one edge down the tree.
  actionSlots: number
  onRowDefaultAction?: (nodes: TreeNode<T>[]) => void
  onRowContextMenu?: (node: TreeNode<T>, event: React.MouseEvent) => void
  onRowDragStart?: (
    event: React.DragEvent<HTMLElement>,
    node: TreeNode<T>,
  ) => void
}

const levelIndentPx = 12

// treeRowLabel describes a row for assistive technology.
function treeRowLabel<T>(
  node: TreeNode<T>,
  hasChildren: boolean,
  isExpanded: boolean,
): string {
  let label = node.name
  if (node.detail) label += `, ${node.detail}`
  if (!hasChildren) return label

  label += `, ${isExpanded ? 'expanded' : 'collapsed'}`
  // A status row, such as Loading or Show more, is not an item.
  const count = node.children?.filter((child) => !child.muted).length ?? 0
  if (count) label += `, ${count} ${count === 1 ? 'item' : 'items'}`
  return label
}

// TreeIndentGuides draws one vertical guide per ancestor level.
function TreeIndentGuides({ level }: { level: number }) {
  if (level === 0) return null

  return (
    <div className="pointer-events-none absolute top-0 left-0 h-full">
      {Array.from({ length: level }).map((_, i) => (
        <div
          key={i}
          className="border-foreground/6 tree-guide-position absolute top-0 bottom-0 border-l"
          style={{
            '--tree-guide-left': `${(i + 1) * levelIndentPx + 1.5}px`,
          }}
        />
      ))}
    </div>
  )
}

// TreeRowToggle renders the expand button, or a spacer for a leaf.
function TreeRowToggle<T>({
  node,
  hasChildren,
  isExpanded,
  onToggle,
}: {
  node: TreeNode<T>
  hasChildren: boolean
  isExpanded: boolean
  onToggle: (e: React.MouseEvent) => void
}) {
  // The spacer matches the toggle's width, so a leaf's icon and name line up
  // with its expandable siblings'.
  if (!hasChildren) return <span className="w-5 flex-shrink-0" />

  const Chevron = isExpanded ? LuChevronDown : LuChevronRight

  return (
    <button
      type="button"
      className="hover:bg-foreground/5 rounded p-0.5 transition-colors"
      onClick={onToggle}
      tabIndex={-1}
      aria-label={`${isExpanded ? 'Collapse' : 'Expand'} ${node.name}`}
      aria-controls={node.children
        ?.map((child: TreeNode<T>) => child.id)
        .join(' ')}
    >
      <Chevron className="size-4" aria-hidden="true" />
    </button>
  )
}

// placeholderWidths vary placeholder bars so a loading level reads as names
// of different lengths, and placeholderFades trail the block off.
const placeholderWidths = ['w-28', 'w-40', 'w-20', 'w-32', 'w-24']
const placeholderFades = [
  '',
  'opacity-80',
  'opacity-60',
  'opacity-45',
  'opacity-30',
]

// TreeRowPlaceholder draws a loading row in an item's shape: an icon square
// and a name bar.
function TreeRowPlaceholder({ index }: { index: number }) {
  const bar = 'bg-foreground/10 rounded-xs motion-safe:animate-pulse'
  return (
    <span
      aria-hidden
      className={cn(
        'flex min-w-0 flex-1 items-center gap-1',
        placeholderFades[Math.min(index, placeholderFades.length - 1)],
      )}
    >
      <span className="flex size-4 shrink-0 items-center justify-center">
        <span className={cn(bar, 'size-3')} />
      </span>
      <span
        className={cn(
          bar,
          'h-2 max-w-full',
          placeholderWidths[index % placeholderWidths.length],
        )}
      />
    </span>
  )
}

// TreeRowContent renders the icon, name, detail, and action icons of a row.
function TreeRowContent<T>({
  node,
  isSelected,
  actionSlots,
}: {
  node: TreeNode<T>
  isSelected: boolean
  actionSlots: number
}) {
  if (node.placeholder !== undefined) {
    return <TreeRowPlaceholder index={node.placeholder} />
  }
  return (
    <>
      {node.icon && (
        <span
          className="flex size-4 flex-shrink-0 items-center justify-center"
          aria-hidden="true"
        >
          {node.icon}
        </span>
      )}
      <span
        className={cn(
          'min-w-0 flex-1 truncate',
          node.muted ? 'text-foreground-alt' : 'text-foreground',
          node.current && 'font-medium',
        )}
      >
        {node.name}
      </span>
      {node.detail && (
        <span
          className="text-foreground-alt ml-2 max-w-[42%] min-w-0 shrink truncate tabular-nums"
          title={node.detail}
        >
          {node.detail}
        </span>
      )}
      {actionSlots > 0 && (
        // A fine pointer sees an item's icons on hover, focus or selection, so
        // a long list reads as names; a coarse pointer always sees them. A
        // status row's icons are its command, so they always show. Empty slots
        // lead, so a row's icons sit at the column's end.
        <div
          className={cn(
            'ml-2 flex shrink-0 items-center gap-0.5 transition-opacity',
            !node.muted &&
              'pointer-fine:group-hover/row:opacity-100 pointer-fine:group-focus-visible/row:opacity-100 pointer-fine:opacity-0',
            !node.muted && isSelected && 'pointer-fine:opacity-100',
          )}
        >
          {Array.from(
            { length: actionSlots - (node.icons?.length ?? 0) },
            (_, i) => (
              <span key={'empty' + i} className="size-6" />
            ),
          )}
          {node.icons?.map((iconData, iconIndex) => (
            <button
              type="button"
              key={iconIndex}
              className="text-foreground-alt hover:bg-foreground/5 hover:text-foreground relative flex size-6 items-center justify-center rounded transition-colors [&>svg]:size-3.5"
              onClick={(e) => {
                e.stopPropagation()
                iconData.onClick?.(e)
              }}
              title={iconData.tooltip}
              aria-label={iconData.tooltip}
              tabIndex={-1}
            >
              {iconData.icon}
            </button>
          ))}
        </div>
      )}
    </>
  )
}

// useTreeRowHandlers binds the selection, focus, and drag handlers of a row.
function useTreeRowHandlers<T>({
  node,
  isSelected,
  isFocused,
  onRowDefaultAction,
  onRowContextMenu,
  onRowDragStart,
}: TreeRowProps<T>) {
  const dispatch = use(TreeDispatchContext)

  const handleTreeItemSelect = useCallback(
    (e: React.MouseEvent) => {
      if (node.onActivate) {
        dispatch?.({ type: 'SELECT_NODE', id: node.id, focus: true })
        node.onActivate()
        return
      }
      dispatch?.({
        type: 'SELECT_NODE',
        id: node.id,
        range: e.shiftKey,
        toggle: e.ctrlKey || e.metaKey || isSelected,
      })
    },
    [dispatch, node, isSelected],
  )

  const handleDoubleClick = useCallback(
    (e: React.MouseEvent) => {
      e.preventDefault()
      e.stopPropagation()
      // A command row ran on the first click.
      if (!node.onActivate) onRowDefaultAction?.([node])
    },
    [node, onRowDefaultAction],
  )

  const handleContextMenu = useCallback(
    (e: React.MouseEvent) => {
      e.preventDefault()
      if (!isSelected) {
        dispatch?.({ type: 'SELECT_NODE', id: node.id })
      }
      onRowContextMenu?.(node, e)
    },
    [dispatch, isSelected, node, onRowContextMenu],
  )

  const handleToggle = useCallback(
    (e: React.MouseEvent) => {
      e.preventDefault()
      e.stopPropagation()
      dispatch?.({ type: 'TOGGLE_EXPAND', id: node.id })
    },
    [dispatch, node.id],
  )

  const handleTreeItemFocus = useCallback(
    (e: React.FocusEvent) => {
      if (e.target === e.currentTarget && !isFocused) {
        dispatch?.({ type: 'SELECT_NODE', id: node.id, focus: true })
      }
    },
    [dispatch, isFocused, node.id],
  )

  const handleTreeItemKeyDown = useCallback((e: React.KeyboardEvent) => {
    if (e.key !== 'Enter' && e.key !== ' ') return
    e.preventDefault()
    e.currentTarget.dispatchEvent(
      new MouseEvent('click', { bubbles: true, cancelable: true }),
    )
  }, [])

  // The focused row claims DOM focus only from the page body or from within
  // its tree, so rows that mount late never pull focus out of a dialog input.
  const handleRef = useCallback(
    (el: HTMLDivElement | null) => {
      if (isFocused && el && document.activeElement !== el) {
        requestAnimationFrame(() => {
          const active = document.activeElement
          const tree = el.closest('[role="tree"]')
          if (active && active !== document.body && !tree?.contains(active)) {
            return
          }
          el.focus({ preventScroll: true })
          el.scrollIntoView({ block: 'nearest' })
        })
      }
    },
    [isFocused],
  )

  const onDragStart = useCallback(
    (e: React.DragEvent<HTMLElement>) => onRowDragStart?.(e, node),
    [onRowDragStart, node],
  )

  return {
    handleTreeItemSelect,
    handleDoubleClick,
    handleContextMenu,
    handleToggle,
    handleTreeItemFocus,
    handleTreeItemKeyDown,
    handleRef,
    onDragStart: node.onDragStart ? onDragStart : undefined,
  }
}

// treeRowClass styles a row: a selected row is tinted, the current row is
// tinted fainter, and either carries a bar at its start, full brand for the
// current one.
function treeRowClass(
  isSelected: boolean,
  current: boolean,
  index: number,
): string {
  return cn(
    'tree-row-indent group/row relative flex h-full cursor-pointer items-center gap-1 py-1 text-xs select-none',
    'border-foreground/6 border-b outline-none transition-colors',
    'focus-visible:ring-brand/30 focus-visible:ring-1 focus-visible:ring-inset',
    (isSelected || current) &&
      'before:absolute before:inset-y-1 before:left-0 before:w-0.5 before:rounded-full',
    isSelected && 'bg-brand/10 before:bg-brand/60',
    current && 'before:bg-brand',
    !isSelected && 'hover:bg-background-card/50',
    !isSelected && index % 2 === 1 && 'bg-background-card/20',
    current && !isSelected && 'bg-brand/5',
  )
}

// treeRowDescription reads a row's level and its open, selected and focused
// states to a screen reader.
function treeRowDescription(
  level: number,
  current: boolean,
  isSelected: boolean,
  isFocused: boolean,
): string {
  return `Level ${level + 1}${current ? ', open' : ''}${isSelected ? ', selected' : ''}${isFocused ? ', focused' : ''}`
}

// TreeRowImpl renders one row from its own selection, focus, and expansion, so
// a change of the tree state renders only the rows it changes.
function TreeRowImpl<T = void>(props: TreeRowProps<T>) {
  const { node, level, index, isSelected, isFocused } = props
  const hasChildren = isExpandable(node)
  const isExpanded = hasChildren && props.isExpanded
  const handlers = useTreeRowHandlers(props)

  return (
    <div
      className={treeRowClass(isSelected, !!node.current, index)}
      draggable={!!node.onDragStart}
      onDragStart={handlers.onDragStart}
      style={{
        '--tree-row-padding-left': `${level * levelIndentPx + 4}px`,
        '--tree-row-padding-right': '8px',
        '--tree-row-min-height': '28px',
      }}
      onClick={handlers.handleTreeItemSelect}
      onKeyDown={handlers.handleTreeItemKeyDown}
      onDoubleClick={handlers.handleDoubleClick}
      onContextMenu={handlers.handleContextMenu}
      role="treeitem"
      aria-selected={isSelected}
      aria-expanded={hasChildren ? isExpanded : undefined}
      aria-level={level + 1}
      aria-current={node.current ? 'true' : undefined}
      aria-setsize={node.children?.length}
      aria-posinset={level + 1}
      aria-label={treeRowLabel(node, hasChildren, isExpanded)}
      aria-description={treeRowDescription(
        level,
        !!node.current,
        isSelected,
        isFocused,
      )}
      tabIndex={isFocused ? 0 : -1}
      onFocus={handlers.handleTreeItemFocus}
      ref={handlers.handleRef}
      data-autofocus={isFocused || undefined}
      data-focused={isFocused || undefined}
      id={node.id}
    >
      <TreeIndentGuides level={level} />
      <TreeRowToggle
        node={node}
        hasChildren={hasChildren}
        isExpanded={isExpanded}
        onToggle={handlers.handleToggle}
      />
      <TreeRowContent
        node={node}
        isSelected={isSelected}
        actionSlots={props.actionSlots}
      />
    </div>
  )
}

// TreeRow renders one tree row, skipping renders while its props are unchanged.
export const TreeRow = memo(TreeRowImpl) as typeof TreeRowImpl
