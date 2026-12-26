/* eslint-disable react-doctor/no-giant-component */
import { CommandFocusContext } from '@s4wave/sdk/command/command.pb.js'
import { focusContextDomProps } from '@s4wave/web/command/focus-context.js'
import { matchListCommandAction } from '@s4wave/web/command/list-bindings.js'
import { useCallback, useEffect, useMemo, useRef, useState } from 'react'
import { List as VirtualList, ListImperativeAPI } from 'react-window'
import { cn } from '@s4wave/web/style/utils.js'
import isEqual from '@s4wave/web/util/isEqual.js'
import { ListItem } from './ListItem.js'
import { isEditableElement } from './focus.js'
import {
  ListAction,
  ListDispatch,
  ListState,
  ListStateHandle,
  ListStateContext,
  ListDispatchContext,
  SortDirection,
  listReducer,
  translateIndicesToNewOrder,
} from './ListState.js'

export interface RowComponentProps<T> {
  item: ListItem<T>
  itemIndex: number
  onRowClick: (
    index: number,
    item: ListItem<T>,
    event: React.MouseEvent,
    clickCount: number,
  ) => void
  onContextMenu: (
    index: number,
    item: ListItem<T>,
    event: React.MouseEvent,
  ) => void
  style: React.CSSProperties
  ariaAttributes: {
    'aria-posinset': number
    'aria-setsize': number
    role: 'listitem'
  }
}

export type ListSortFn<T> = (
  items: ListItem<T>[],
  sortKey: string,
  sortDirection: SortDirection,
) => ListItem<T>[]

export interface RenderHeaderProps {
  state: ListState
  dispatch: ListDispatch
}

export interface ListProps<T = void> {
  items: ListItem<T>[]
  placeholder?: React.ReactNode
  className?: string
  rowHeight?: number
  rowComponent: React.ComponentType<RowComponentProps<T>>
  onRowDefaultAction?: (items: ListItem<T>[]) => void
  header?: React.ReactNode
  renderHeader?: (props: RenderHeaderProps) => React.ReactNode
  sortFn?: ListSortFn<T>
  // state is the selection, focus, and sort the List shows and changes, from
  // useListState.
  state: ListStateHandle
  // label is the list's accessible name.
  label?: string
  onRowContextMenu?: (item: ListItem<T>, event: React.MouseEvent) => void
}

// List renders a virtualized list with keyboard navigation and selection.
export function List<T>({
  items,
  placeholder,
  className,
  rowHeight = 24,
  rowComponent: RowComponentProp,
  onRowDefaultAction,
  header,
  renderHeader,
  sortFn,
  state: [state, update],
  label = 'List',
  onRowContextMenu,
}: ListProps<T>) {
  const listRef = useRef<ListImperativeAPI | null>(null)

  // Track sorted items for the reducer. Use a ref to avoid a stale closure.
  const sortedItemsRef = useRef<ListItem<T>[]>(items)

  const dispatch = useCallback(
    (action: ListAction) =>
      update((prev) => listReducer(sortedItemsRef.current, prev, action)),
    [update],
  )

  // Compute sorted items based on current state
  const sortedItems = useMemo(() => {
    if (!sortFn) return items
    if (!state.sortKey) return items
    return sortFn(items, state.sortKey, state.sortDirection ?? 'asc')
  }, [items, sortFn, state.sortKey, state.sortDirection])

  // Track previous sorted items for index translation
  const prevSortedItemsRef = useRef<ListItem<T>[]>(sortedItems)

  // Update sortedItemsRef for reducer
  useEffect(() => {
    sortedItemsRef.current = sortedItems
  }, [sortedItems])

  // Translate indices when sort order changes
  useEffect(() => {
    const prev = prevSortedItemsRef.current
    if (prev !== sortedItems) {
      const translation = translateIndicesToNewOrder(state, prev, sortedItems)
      if (translation) {
        dispatch({
          type: 'UPDATE_INDICES',
          focusedIndex: translation.focusedIndex,
          lastSelectedIndex: translation.lastSelectedIndex,
        })
      }
      prevSortedItemsRef.current = sortedItems
    }
  }, [sortedItems, state, dispatch])

  // Store state ref for callbacks
  const stateRef = useRef<ListState>(state)
  const pendingDeselectRef = useRef<number | null>(null)
  useEffect(() => {
    stateRef.current = state
  }, [state])

  const handleOpenItems = useCallback(() => {
    const { selectedIds, focusedIndex } = stateRef.current
    const selectedItemIds = new Set(selectedIds)

    // The focus can move without the selection. Opening a focused row outside
    // the selection selects and opens that row alone.
    const focused =
      focusedIndex === undefined
        ? undefined
        : sortedItemsRef.current.at(focusedIndex)
    if (focused && !selectedItemIds.has(focused.id)) {
      dispatch({ type: 'SELECT_ITEM', id: focused.id })
      onRowDefaultAction?.([focused])
      return
    }
    onRowDefaultAction?.(
      sortedItemsRef.current.filter((item) => selectedItemIds.has(item.id)),
    )
  }, [dispatch, onRowDefaultAction])

  const handleRowClick = useCallback(
    (
      _index: number,
      { id }: ListItem<T>,
      event: React.MouseEvent,
      clickCount: number,
    ) => {
      const isRangeSelection = event.shiftKey
      const isToggleSelection = event.ctrlKey || event.metaKey

      if (!isRangeSelection && !isToggleSelection) {
        const isDoubleClick = clickCount === 2
        if (isDoubleClick) {
          if (pendingDeselectRef.current != null) {
            clearTimeout(pendingDeselectRef.current)
            pendingDeselectRef.current = null
          }
          const selectedItemsIds = stateRef.current?.selectedIds
          const selected = sortedItemsRef.current.filter(
            (v) => v.id === id || selectedItemsIds?.some((sid) => sid === v.id),
          )
          if (selected.length && onRowDefaultAction) {
            onRowDefaultAction(selected)
          }
          return
        }

        if (clickCount && clickCount !== 1) return

        // If clicking on an already-selected item, defer deselection so a
        // double-click can still open all selected items. If no double-click
        // follows, collapse to single selection. Matches Finder/Explorer.
        const selectedItemsIds = stateRef.current?.selectedIds
        if (selectedItemsIds?.includes(id)) {
          if (selectedItemsIds.length > 1) {
            pendingDeselectRef.current = window.setTimeout(() => {
              pendingDeselectRef.current = null
              dispatch({ type: 'SELECT_ITEM', id })
            }, 250)
          }
          return
        }
      }

      dispatch({
        type: 'SELECT_ITEM',
        id,
        range: isRangeSelection,
        toggle: isToggleSelection,
      })
    },
    [dispatch, onRowDefaultAction],
  )

  const handleContextMenu = useCallback(
    (_index: number, item: ListItem<T>, event: React.MouseEvent) => {
      if (item.id && !stateRef.current?.selectedIds?.includes(item.id)) {
        dispatch({
          type: 'SELECT_ITEM',
          id: item.id,
        })
      }
      onRowContextMenu?.(item, event)
    },
    [dispatch, onRowContextMenu],
  )

  const [listFocused, setListFocused] = useState(false)

  const handleListFocus = useCallback(() => {
    setListFocused(true)
  }, [])

  const handleListBlur = useCallback((e: React.FocusEvent<HTMLDivElement>) => {
    if (!e.currentTarget.contains(e.relatedTarget as Node | null)) {
      setListFocused(false)
    }
  }, [])

  const handleKeyDown = useCallback(
    (e: React.KeyboardEvent) => {
      const matched = matchListCommandAction(e, 'list')
      if (!matched) return

      const { ctrlKey, metaKey } = e
      let { shiftKey } = e
      let focus = ctrlKey || metaKey
      let toggle = false
      let offset: number | undefined
      let id: string | undefined

      switch (matched.action) {
        case 'select-all':
          e.preventDefault()
          dispatch({
            type: 'SELECT_ITEM',
            all: true,
          })
          return

        case 'open':
          e.preventDefault()
          handleOpenItems()
          return

        case 'move-up':
          if (matched.spec.shift) shiftKey = true
          offset = -1
          break

        case 'move-down':
          if (matched.spec.shift) shiftKey = true
          offset = 1
          break

        case 'first':
          id = sortedItemsRef.current[0]?.id
          if (id === undefined) return
          break

        case 'last':
          id = sortedItemsRef.current.at(-1)?.id
          if (id === undefined) return
          break

        case 'toggle-select':
          offset = 0
          toggle = true
          focus = false
          break

        default:
          return
      }

      e.preventDefault()
      dispatch({
        type: 'SELECT_ITEM',
        id,
        offset,
        toggle,
        focus,
        range: shiftKey,
      })
    },
    [dispatch, handleOpenItems],
  )

  useEffect(() => {
    if (
      listRef?.current &&
      typeof state.lastSelectedIndex === 'number' &&
      state.lastSelectedIndex >= 0 &&
      state.lastSelectedIndex < sortedItems.length
    ) {
      listRef.current.scrollToRow({
        index: state.lastSelectedIndex,
        align: 'smart',
      })
    }
  }, [state.lastSelectedIndex, sortedItems.length])

  const [visibleItems, setVisibleItems] = useState<{
    visibleStartIndex: number
    visibleStopIndex: number
  } | null>(null)

  const onRowsRendered = useCallback(
    (
      visibleRows: { startIndex: number; stopIndex: number },
      _allRows: { startIndex: number; stopIndex: number },
    ) => {
      setVisibleItems((prev) => {
        const next = {
          visibleStartIndex: visibleRows.startIndex,
          visibleStopIndex: visibleRows.stopIndex,
        }
        return isEqual(next, prev) ? prev : next
      })
    },
    [],
  )

  const focusedIndexVisible =
    state.focusedIndex !== undefined &&
    visibleItems &&
    state.focusedIndex >= visibleItems.visibleStartIndex &&
    state.focusedIndex <= visibleItems.visibleStopIndex

  // Restore a keyboard target when the focused row leaves the viewport.
  const listContainerRef = useRef<HTMLDivElement>(null)
  useEffect(() => {
    // Keep typing in an editor while missing row indices are reconciled.
    if (
      !focusedIndexVisible &&
      !isEditableElement(document.activeElement) &&
      listContainerRef.current
    ) {
      listContainerRef.current.focus()
    }
  }, [focusedIndexVisible])

  const RowComponentInternal = useCallback(
    ({
      index,
      style,
      ariaAttributes,
    }: {
      index: number
      style: React.CSSProperties
      ariaAttributes: {
        'aria-posinset': number
        'aria-setsize': number
        role: 'listitem'
      }
    }) => {
      const item = sortedItems[index]
      return (
        <RowComponentProp
          item={item}
          itemIndex={index}
          onRowClick={handleRowClick}
          onContextMenu={handleContextMenu}
          style={style}
          ariaAttributes={ariaAttributes}
        />
      )
    },
    [sortedItems, handleRowClick, handleContextMenu, RowComponentProp],
  )

  // Render header with state and dispatch if renderHeader is provided
  const headerContent = useMemo(() => {
    if (renderHeader) {
      return renderHeader({ state, dispatch })
    }
    return header
  }, [renderHeader, state, dispatch, header])

  return (
    <ListStateContext.Provider value={state}>
      <ListDispatchContext.Provider value={dispatch}>
        <div
          className={cn(
            'flex min-h-0 flex-1 flex-col overflow-hidden',
            className,
          )}
          role="group"
          aria-label={label}
        >
          {headerContent}

          <div
            ref={listContainerRef}
            tabIndex={focusedIndexVisible ? -1 : 0}
            role="rowgroup"
            className="focus-visible:outline-brand flex min-h-0 flex-1 flex-col overflow-hidden p-0.5 outline-none focus-visible:outline-1 focus-visible:-outline-offset-1 focus-visible:outline-solid"
            {...(listFocused
              ? focusContextDomProps(CommandFocusContext.LIST)
              : undefined)}
            onFocus={handleListFocus}
            onBlur={handleListBlur}
            onKeyDown={handleKeyDown}
          >
            {sortedItems.length === 0 ? (
              placeholder === null ? null : (
                <div className="text-foreground-alt flex flex-1 items-center justify-center p-4">
                  {placeholder ?? 'No items'}
                </div>
              )
            ) : (
              <VirtualList
                listRef={listRef}
                rowHeight={rowHeight}
                rowCount={sortedItems.length}
                onRowsRendered={onRowsRendered}
                rowComponent={RowComponentInternal}
                rowProps={{}}
                className="flex-1"
              />
            )}
          </div>
        </div>
      </ListDispatchContext.Provider>
    </ListStateContext.Provider>
  )
}
