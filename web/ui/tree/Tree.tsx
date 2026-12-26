import { useCallback, useState, useEffect, useMemo, useRef } from 'react'
import { CommandFocusContext } from '@s4wave/sdk/command/command.pb.js'
import { focusContextDomProps } from '@s4wave/web/command/focus-context.js'
import { matchListCommandAction } from '@s4wave/web/command/list-bindings.js'
import { List, useListRef, type RowComponentProps } from 'react-window'
import {
  coarsePointerQuery,
  useMediaQuery,
} from '@s4wave/web/hooks/useMediaQuery.js'
import { isExpandable, TreeNode } from './TreeNode.js'
import {
  findNodeById,
  findParentNode,
  getVisibleNodes,
  treeReducer,
  TreeAction,
  TreeState,
  TreeStateHandle,
  TreeStateContext,
  TreeDispatchContext,
} from './TreeState.js'
import { TreeRow, type TreeRowProps } from './TreeRow.js'
import { cn } from '@s4wave/web/style/utils.js'

export interface TreeProps<T = void> {
  nodes: TreeNode<T>[]
  // state is the expansion, selection, and focus the Tree shows and changes,
  // from useTreeState.
  state: TreeStateHandle
  placeholder?: React.ReactNode
  // label names the tree for assistive technology.
  label?: string
  className?: string
  onRowDefaultAction?: (nodes: TreeNode<T>[]) => void
  onRowContextMenu?: (node: TreeNode<T>, event: React.MouseEvent) => void
}

// treeRowHeight and coarseTreeRowHeight are the heights of a row slot for a
// fine and a coarse pointer: the expand button, the row padding, and the bottom
// border. The coarse button keeps the 44px target of web/style/app.css.
const treeRowHeight = 29
const coarseTreeRowHeight = 53

// TreeRowEntry is a visible node and its depth.
interface TreeRowEntry<T> {
  node: TreeNode<T>
  level: number
}

// flattenTree returns the visible nodes in display order.
function flattenTree<T>(
  nodes: TreeNode<T>[],
  expandedIds: Set<string>,
): TreeRowEntry<T>[] {
  const rows: TreeRowEntry<T>[] = []
  const visit = (node: TreeNode<T>, level: number) => {
    rows.push({ node, level })
    if (node.children && expandedIds.has(node.id)) {
      for (const child of node.children) visit(child, level + 1)
    }
  }
  for (const node of nodes) visit(node, 0)
  return rows
}

// TreeListRowProps are the props the list passes to every rendered row.
type TreeListRowProps<T> = Pick<
  TreeRowProps<T>,
  'onRowDefaultAction' | 'onRowContextMenu' | 'onRowDragStart'
> & {
  rows: TreeRowEntry<T>[]
  state: TreeState
  actionSlots: number
}

// TreeListRow renders the row at index inside the list's positioned slot.
function TreeListRow<T>({
  index,
  style,
  rows,
  state,
  actionSlots,
  onRowDefaultAction,
  onRowContextMenu,
  onRowDragStart,
}: RowComponentProps<TreeListRowProps<T>>) {
  const { node, level } = rows[index]
  return (
    <div role="none" style={style}>
      <TreeRow
        node={node}
        level={level}
        index={index}
        isSelected={state.selectedIds.has(node.id)}
        isFocused={state.focusedId === node.id}
        isExpanded={state.expandedIds.has(node.id)}
        actionSlots={actionSlots}
        onRowDefaultAction={onRowDefaultAction}
        onRowContextMenu={onRowContextMenu}
        onRowDragStart={onRowDragStart}
      />
    </div>
  )
}

// findNodes returns the nodes with the given ids, leaving out missing ones.
function findNodes<T>(nodes: TreeNode<T>[], ids: string[]): TreeNode<T>[] {
  return ids.flatMap((id) => findNodeById(nodes, id) ?? [])
}

// withDefaultFocus focuses the first node while no node has focus.
function withDefaultFocus(state: TreeState, firstId?: string): TreeState {
  if (state.focusedId != null || firstId == null) return state
  return {
    ...state,
    focusedId: firstId,
    lastSelectedId: state.lastSelectedId ?? firstId,
  }
}

// Tree renders a hierarchical tree with keyboard navigation and selection. It
// renders only the rows near the visible part of the tree.
export function Tree<T>({
  nodes,
  state: [storedState, update],
  placeholder,
  label = 'Tree navigation',
  className,
  onRowDefaultAction,
  onRowContextMenu,
}: TreeProps<T>) {
  const firstNodeID = nodes[0]?.id
  const state = useMemo(
    () => withDefaultFocus(storedState, firstNodeID),
    [storedState, firstNodeID],
  )

  const rows = useMemo(
    () => flattenTree(nodes, state.expandedIds),
    [nodes, state.expandedIds],
  )
  const actionSlots = useMemo(
    () => rows.reduce((n, { node }) => Math.max(n, node.icons?.length ?? 0), 0),
    [rows],
  )

  // Handlers read the latest nodes, rows, and state through refs, so they stay
  // stable and the rows they reach skip renders.
  const nodesRef = useRef<TreeNode<T>[]>(nodes)
  const rowsRef = useRef(rows)
  const stateRef = useRef(state)
  useEffect(() => {
    nodesRef.current = nodes
    rowsRef.current = rows
    stateRef.current = state
  }, [nodes, rows, state])

  const dispatch = useCallback(
    (action: TreeAction) =>
      update((prev) =>
        treeReducer<T>(
          nodesRef.current,
          withDefaultFocus(prev, nodesRef.current[0]?.id),
          action,
        ),
      ),
    [update],
  )

  const [treeFocused, setTreeFocused] = useState(false)

  const handleTreeBlur = useCallback((e: React.FocusEvent<HTMLDivElement>) => {
    if (!e.currentTarget.contains(e.relatedTarget as Node | null)) {
      setTreeFocused(false)
    }
  }, [])

  const handleKeyDown = useCallback(
    (e: React.KeyboardEvent) => {
      const matched = matchListCommandAction(e, 'tree')
      if (!matched) return

      const metaKey = e.metaKey || e.ctrlKey
      const shiftKey = e.shiftKey

      const focusedNode = state.focusedId
        ? findNodeById(nodes, state.focusedId)
        : undefined

      switch (matched.action) {
        case 'open': {
          if (focusedNode?.onActivate) {
            focusedNode.onActivate()
          } else if (focusedNode) {
            dispatch({ type: 'SELECT_NODE', id: focusedNode.id })
            if (onRowDefaultAction) {
              // Open the whole selection only from one of its own nodes. The
              // focus can move without the selection.
              const openIds = state.selectedIds.has(focusedNode.id)
                ? Array.from(state.selectedIds)
                : [focusedNode.id]
              onRowDefaultAction(findNodes(nodes, openIds))
            } else if (isExpandable(focusedNode)) {
              dispatch({ type: 'TOGGLE_EXPAND', id: focusedNode.id })
            }
          }
          break
        }

        case 'toggle-node': {
          if (focusedNode) {
            if (isExpandable(focusedNode)) {
              dispatch({ type: 'TOGGLE_EXPAND', id: focusedNode.id })
            } else {
              dispatch({
                type: 'SELECT_NODE',
                id: focusedNode.id,
                toggle: true,
              })
            }
          }
          break
        }

        case 'first': {
          if (nodes.length > 0) {
            dispatch({ type: 'SELECT_NODE', id: nodes[0].id, focus: metaKey })
          }
          break
        }

        case 'last': {
          const visibleNodes = getVisibleNodes(nodes, state.expandedIds)
          if (visibleNodes.length > 0) {
            const lastNode = visibleNodes[visibleNodes.length - 1]
            dispatch({ type: 'SELECT_NODE', id: lastNode.id, focus: metaKey })
          }
          break
        }

        case 'move-up': {
          dispatch({
            type: 'SELECT_NODE',
            offset: -1,
            focus: metaKey,
            range: shiftKey,
          })
          break
        }

        case 'move-down': {
          dispatch({
            type: 'SELECT_NODE',
            offset: 1,
            focus: metaKey,
            range: shiftKey,
          })
          break
        }

        case 'collapse-or-parent': {
          if (!focusedNode) break

          if (state.expandedIds.has(focusedNode.id)) {
            dispatch({ type: 'TOGGLE_EXPAND', id: focusedNode.id })
          } else {
            const parent = findParentNode(nodes, focusedNode.id)
            if (parent) {
              dispatch({
                type: 'SELECT_NODE',
                id: parent.id,
                focus: metaKey,
              })
            }
          }
          break
        }

        case 'expand-or-child': {
          if (!focusedNode || !isExpandable(focusedNode)) break

          const firstChild = focusedNode.children?.[0]
          if (!state.expandedIds.has(focusedNode.id)) {
            dispatch({ type: 'TOGGLE_EXPAND', id: focusedNode.id })
            if (firstChild) {
              dispatch({
                type: 'SELECT_NODE',
                id: firstChild.id,
                focus: metaKey,
              })
            }
          } else if (firstChild) {
            dispatch({
              type: 'SELECT_NODE',
              id: firstChild.id,
              focus: metaKey,
            })
          }
          break
        }
        default:
          return
      }

      e.preventDefault()
    },
    [dispatch, state, nodes, onRowDefaultAction],
  )

  // A dragged row that is not selected becomes the selection it drags.
  const handleRowDragStart = useCallback(
    (e: React.DragEvent<HTMLElement>, node: TreeNode<T>) => {
      const current = stateRef.current
      if (!node.onDragStart) return
      if (current.selectedIds.has(node.id)) {
        node.onDragStart(e, node, current)
        return
      }
      dispatch({ type: 'SELECT_NODE', id: node.id })
      node.onDragStart(e, node, {
        ...current,
        selectedIds: new Set([node.id]),
      })
    },
    [dispatch],
  )

  // Scroll the focused row into view when the focus moves, mounting the row.
  const listRef = useListRef(null)
  useEffect(() => {
    const index = rowsRef.current.findIndex(
      (row) => row.node.id === state.focusedId,
    )
    if (index !== -1) {
      listRef.current?.scrollToRow({ index, align: 'smart' })
    }
  }, [listRef, state.focusedId])

  const coarsePointer = useMediaQuery(coarsePointerQuery)
  const rowProps = useMemo(
    (): TreeListRowProps<T> => ({
      rows,
      state,
      actionSlots,
      onRowDefaultAction,
      onRowContextMenu,
      onRowDragStart: handleRowDragStart,
    }),
    [
      rows,
      state,
      actionSlots,
      onRowDefaultAction,
      onRowContextMenu,
      handleRowDragStart,
    ],
  )

  return (
    <TreeStateContext.Provider value={state}>
      <TreeDispatchContext.Provider value={dispatch}>
        <div
          className={cn(
            'group flex min-h-0 flex-1 flex-col outline-none focus:outline-none',
            className,
          )}
          role="tree"
          tabIndex={state.focusedId != null ? -1 : 0}
          aria-label={label}
          aria-multiselectable="true"
          aria-orientation="vertical"
          onFocus={(e) => {
            setTreeFocused(true)
            if (e.target !== e.currentTarget || !state.focusedId) return
            const focusedElement = document.getElementById(state.focusedId)
            if (!focusedElement) return
            e.preventDefault()
            requestAnimationFrame(() => {
              focusedElement.focus({ preventScroll: true })
              focusedElement.scrollIntoView({ block: 'nearest' })
            })
          }}
          aria-describedby="tree-instructions"
          aria-activedescendant={
            state.focusedId ? `${state.focusedId}` : undefined
          }
          {...(treeFocused
            ? focusContextDomProps(CommandFocusContext.TREE)
            : undefined)}
          onBlur={handleTreeBlur}
          onKeyDown={handleKeyDown}
        >
          <div id="tree-instructions" className="sr-only">
            Use arrow keys or j/k to navigate, Enter to select, and h/l to
            collapse/expand nodes
          </div>
          {nodes.length === 0 ? (
            <div className="text-foreground-alt flex flex-1 items-center justify-center p-4">
              {placeholder ?? 'No items'}
            </div>
          ) : (
            <List
              role="none"
              className="min-h-0"
              listRef={listRef}
              defaultHeight={600}
              overscanCount={8}
              rowComponent={TreeListRow<T>}
              rowCount={rows.length}
              rowHeight={coarsePointer ? coarseTreeRowHeight : treeRowHeight}
              rowProps={rowProps}
            />
          )}
        </div>
      </TreeDispatchContext.Provider>
    </TreeStateContext.Provider>
  )
}
