import React, { useCallback, useMemo, useRef, useState } from 'react'

import {
  APP_DRAG_VERSION,
  clearActiveAppDragEnvelope,
  writeAppDragEnvelope,
} from '@s4wave/web/dnd/app-drag.js'
import { usePhoneShell } from '@s4wave/web/hooks/usePhoneShell.js'
import { cn } from '@s4wave/web/style/utils.js'
import {
  DropdownMenu,
  DropdownMenuContent,
  DropdownMenuItem,
  DropdownMenuSeparator,
  DropdownMenuShortcut,
  DropdownMenuSub,
  DropdownMenuSubContent,
  DropdownMenuSubTrigger,
  DropdownMenuTrigger,
} from '@s4wave/web/ui/DropdownMenu.js'
import { DropdownMenuGhostAnchor } from '@s4wave/web/ui/DropdownMenuGhostAnchor.js'

import { Frame } from './frame.js'
import { BottomBarBreadcrumbSeparator } from './breadcrumb-separator.js'
import {
  type BottomBarContextMenuAction,
  type BottomBarContextMenuItem,
  type BottomBarContextMenuOpenKind,
  type BottomBarItem,
  useBottomBarDismissMenu,
  useBottomBarItems,
  useBottomBarOpenMenu,
  useBottomBarOverlayHostRef,
  useBottomBarSetOpenMenu,
} from './bottom-bar-context.js'
import {
  BottomBarItem as BottomBarButton,
  type BottomBarSecondaryActivation,
  type IBottomBarItemProps,
} from './bottom-bar-item.js'

// ViewerFrameProps are properties for ViewerFrame.
export interface ViewerFrameProps {
  right?: React.ReactNode
  className?: string
  children?: React.ReactNode
}

interface BottomBarContextMenuState {
  itemId: string
  x: number
  y: number
  openKind: BottomBarContextMenuOpenKind
}

interface BottomBarButtonSlotProps {
  item: BottomBarItem
  openMenu: string
  activateMenu: (id: string) => void
  openContextMenu?: (
    item: BottomBarItem,
    activation: BottomBarSecondaryActivation,
  ) => void
  contextMenuOpen?: boolean
  // canDrag lets an item with an app path be dragged into the window layout.
  canDrag?: boolean
  className?: string
}

// writeBottomBarItemDrag writes an item's level as an app drag that opens
// appPath. The shell layouts open it as a tab where it is dropped, the same
// way they open a dragged file.
function writeBottomBarItemDrag(
  event: React.DragEvent<HTMLButtonElement>,
  item: BottomBarItem,
  appPath: string,
) {
  writeAppDragEnvelope(event.dataTransfer, {
    version: APP_DRAG_VERSION,
    items: [
      {
        id: item.id,
        label: typeof item.menuLabel === 'string' ? item.menuLabel : undefined,
        capabilities: [
          {
            kind: 'openable',
            value: { case: 'route', value: { routePath: appPath } },
          },
        ],
      },
    ],
  })
  event.dataTransfer.effectAllowed = 'copy'
}

function BottomBarButtonSlot({
  item,
  openMenu,
  activateMenu,
  openContextMenu,
  contextMenuOpen,
  canDrag,
  className,
}: BottomBarButtonSlotProps) {
  const selected = openMenu === item.id
  const button = item.button(
    selected,
    () => activateMenu(item.id),
    cn(selected && 'bg-bar-item-selected', className),
  )
  if (!React.isValidElement(button) || button.type !== BottomBarButton) {
    return button
  }

  // Add the frame's gestures to a standard item button: dragging the level
  // out by its app path and opening its context menu.
  const extra: Partial<IBottomBarItemProps> = {}
  const appPath = canDrag ? item.appPath : undefined
  if (appPath) {
    extra.draggable = true
    extra.onDragStart = (event) => writeBottomBarItemDrag(event, item, appPath)
    extra.onDragEnd = clearActiveAppDragEnvelope
  }
  const hasContextMenu = (item.contextMenuItems?.length ?? 0) > 0
  if (hasContextMenu && openContextMenu) {
    extra.onSecondaryActivate = (activation: BottomBarSecondaryActivation) => {
      openContextMenu(item, activation)
    }
    extra.contextMenuOpen = contextMenuOpen
  }
  if (Object.keys(extra).length === 0) return button

  return React.cloneElement(
    button as React.ReactElement<IBottomBarItemProps>,
    extra,
  )
}

function CollapsedBottomBarItems({
  items,
  openMenu,
  activateMenu,
  openContextMenu,
  contextMenuOpenItemId,
}: {
  items: BottomBarItem[]
  openMenu: string
  activateMenu: (id: string) => void
  openContextMenu?: (
    item: BottomBarItem,
    activation: BottomBarSecondaryActivation,
  ) => void
  contextMenuOpenItemId?: string
}) {
  const selected = items.some((item) => item.id === openMenu)

  return (
    <DropdownMenu>
      <DropdownMenuTrigger asChild>
        <BottomBarButton
          selected={selected}
          className={cn('px-1.5', selected && 'bg-bar-item-selected')}
          aria-label="Open hidden bottom bar items"
        >
          ...
        </BottomBarButton>
      </DropdownMenuTrigger>
      <DropdownMenuContent side="top" align="start" className="max-w-72">
        {items.map((item) => {
          const itemSelected = openMenu === item.id
          const hasContextMenu = (item.contextMenuItems?.length ?? 0) > 0
          return (
            <DropdownMenuItem
              key={item.id}
              onSelect={() => activateMenu(item.id)}
              aria-haspopup={hasContextMenu ? 'menu' : undefined}
              aria-expanded={
                hasContextMenu ? contextMenuOpenItemId === item.id : undefined
              }
              onContextMenu={(event) => {
                if (!hasContextMenu || !openContextMenu) return
                event.preventDefault()
                event.stopPropagation()
                openContextMenu(item, {
                  openKind: 'mouse',
                  x: event.clientX,
                  y: event.clientY,
                  trigger: event.currentTarget,
                })
              }}
              onKeyDown={(event) => {
                if (!hasContextMenu || !openContextMenu) return
                const keyboardContextMenu =
                  event.key === 'ContextMenu' ||
                  (event.shiftKey && event.key === 'F10')
                if (!keyboardContextMenu) return
                event.preventDefault()
                event.stopPropagation()
                const rect = event.currentTarget.getBoundingClientRect()
                openContextMenu(item, {
                  openKind: 'keyboard',
                  x: rect.left + rect.width / 2,
                  y: rect.top,
                  trigger: event.currentTarget,
                })
              }}
              variant={itemSelected ? 'selected' : 'default'}
            >
              <span className="truncate">{item.menuLabel ?? item.id}</span>
            </DropdownMenuItem>
          )
        })}
      </DropdownMenuContent>
    </DropdownMenu>
  )
}

function BottomBarContextMenu({
  item,
  state,
  setOpenMenu,
  onClose,
  returnFocusRef,
}: {
  item: BottomBarItem | undefined
  state: BottomBarContextMenuState | null
  setOpenMenu: (id: string) => void
  onClose: () => void
  returnFocusRef: React.RefObject<HTMLElement | null>
}) {
  const items = item?.contextMenuItems ?? []
  const open = !!item && !!state && items.length > 0

  return (
    <DropdownMenu
      open={open}
      onOpenChange={(nextOpen) => {
        if (!nextOpen) onClose()
      }}
    >
      <DropdownMenuTrigger asChild>
        <DropdownMenuGhostAnchor x={state?.x ?? 0} y={state?.y ?? 0} />
      </DropdownMenuTrigger>
      <DropdownMenuContent
        side="top"
        align="center"
        className="max-w-72 min-w-44"
        aria-label={item?.contextMenuLabel ?? `${item?.id ?? ''} actions`}
        onCloseAutoFocus={(event) => {
          const trigger = returnFocusRef.current
          if (!trigger) return
          event.preventDefault()
          trigger.focus({ preventScroll: true })
          returnFocusRef.current = null
        }}
      >
        {items.map((menuItem) =>
          renderContextMenuItem(menuItem, item, state, setOpenMenu, onClose),
        )}
      </DropdownMenuContent>
    </DropdownMenu>
  )
}

function renderContextMenuItem(
  menuItem: BottomBarContextMenuItem,
  item: BottomBarItem | undefined,
  state: BottomBarContextMenuState | null,
  setOpenMenu: (id: string) => void,
  onClose: () => void,
): React.ReactNode {
  switch (menuItem.type) {
    case 'separator':
      return <DropdownMenuSeparator key={menuItem.id} />
    case 'group':
      return (
        <DropdownMenuSub key={menuItem.id}>
          <DropdownMenuSubTrigger disabled={menuItem.disabled}>
            {menuItem.label}
          </DropdownMenuSubTrigger>
          <DropdownMenuSubContent>
            {menuItem.items.map((child) =>
              renderContextMenuItem(child, item, state, setOpenMenu, onClose),
            )}
          </DropdownMenuSubContent>
        </DropdownMenuSub>
      )
    case 'action':
      return (
        <BottomBarContextMenuActionItem
          key={menuItem.id}
          action={menuItem}
          item={item}
          state={state}
          setOpenMenu={setOpenMenu}
          onClose={onClose}
        />
      )
  }
}

function BottomBarContextMenuActionItem({
  action,
  item,
  state,
  setOpenMenu,
  onClose,
}: {
  action: BottomBarContextMenuAction
  item: BottomBarItem | undefined
  state: BottomBarContextMenuState | null
  setOpenMenu: (id: string) => void
  onClose: () => void
}) {
  const Icon = action.icon

  return (
    <DropdownMenuItem
      disabled={action.disabled}
      variant={action.variant}
      onSelect={() => {
        if (!item || !state) return
        void Promise.resolve(
          action.onSelect({
            itemId: item.id,
            openKind: state.openKind,
            closeMenu: onClose,
            openPrimaryOverlay: () => setOpenMenu(item.id),
          }),
        ).catch((err) => {
          console.warn('bottom bar context menu action failed', err)
        })
      }}
    >
      {Icon ? <Icon className="size-3.5" /> : null}
      <span className="truncate">{action.label}</span>
      {action.shortcut ? (
        <DropdownMenuShortcut>{action.shortcut}</DropdownMenuShortcut>
      ) : null}
    </DropdownMenuItem>
  )
}

// ViewerFrame renders bottom bar items with breadcrumb separators and an overlay.
// Extracted from SessionFrame for reuse in standalone ObjectViewer contexts.
export function ViewerFrame(props: ViewerFrameProps) {
  const items = useBottomBarItems()
  const phoneShell = usePhoneShell()
  const openMenu = useBottomBarOpenMenu() ?? ''
  const setOpenMenu = useBottomBarSetOpenMenu()
  const activateMenu = (id: string) =>
    setOpenMenu?.((current) => (current === id ? '' : id))
  const dismissMenu = useBottomBarDismissMenu(openMenu)
  const overlayHostRef = useBottomBarOverlayHostRef()
  const [contextMenuState, setContextMenuState] =
    useState<BottomBarContextMenuState | null>(null)
  const contextMenuTriggerRef = useRef<HTMLElement | null>(null)

  const openContextMenu = useCallback(
    (item: BottomBarItem, activation: BottomBarSecondaryActivation) => {
      contextMenuTriggerRef.current = activation.trigger
      setContextMenuState({
        itemId: item.id,
        x: activation.x,
        y: activation.y,
        openKind: activation.openKind,
      })
    },
    [],
  )

  const closeContextMenu = useCallback(() => {
    setContextMenuState(null)
  }, [])

  const leftItems = useMemo(
    () => items.filter((item) => item.position !== 'right'),
    [items],
  )
  const rightItems = useMemo(
    () => items.filter((item) => item.position === 'right'),
    [items],
  )

  // A phone has room for the last breadcrumb only: the rest open from the
  // collapsed menu. That breadcrumb gives up label width before a control
  // inside it, such as the viewer selector, is cut off.
  const headCount = phoneShell ? 0 : 1
  const lastClassName = phoneShell ? 'min-w-0 shrink' : undefined
  const left =
    leftItems.length > (phoneShell ? 1 : 3) ? (
      (() => {
        const head = leftItems.slice(0, headCount)
        const last = leftItems[leftItems.length - 1]
        const middle = leftItems.slice(headCount, -1)
        const beforeLast = middle[middle.length - 1]

        return (
          <>
            {head.map((item) => (
              <React.Fragment key={item.id}>
                <BottomBarButtonSlot
                  canDrag={!phoneShell}
                  item={item}
                  openMenu={openMenu}
                  activateMenu={activateMenu}
                  openContextMenu={openContextMenu}
                  contextMenuOpen={contextMenuState?.itemId === item.id}
                />
                <BottomBarBreadcrumbSeparator onClick={item.returnToLevel} />
              </React.Fragment>
            ))}
            <CollapsedBottomBarItems
              items={middle}
              openMenu={openMenu}
              activateMenu={activateMenu}
              openContextMenu={openContextMenu}
              contextMenuOpenItemId={contextMenuState?.itemId}
            />
            <BottomBarBreadcrumbSeparator onClick={beforeLast.returnToLevel} />
            <BottomBarButtonSlot
              canDrag={!phoneShell}
              item={last}
              openMenu={openMenu}
              activateMenu={activateMenu}
              openContextMenu={openContextMenu}
              contextMenuOpen={contextMenuState?.itemId === last.id}
              className={lastClassName}
            />
          </>
        )
      })()
    ) : (
      <>
        {leftItems.map((item, index) => {
          const returnToPrev =
            index > 0 ? leftItems[index - 1].returnToLevel : undefined
          return (
            <React.Fragment key={item.id}>
              {index > 0 && (
                <BottomBarBreadcrumbSeparator onClick={returnToPrev} />
              )}
              <BottomBarButtonSlot
                canDrag={!phoneShell}
                item={item}
                openMenu={openMenu}
                activateMenu={activateMenu}
                openContextMenu={openContextMenu}
                contextMenuOpen={contextMenuState?.itemId === item.id}
                className={
                  index === leftItems.length - 1 ? lastClassName : undefined
                }
              />
            </React.Fragment>
          )
        })}
      </>
    )

  const right = (
    <>
      {rightItems.map((item) => {
        return (
          <React.Fragment key={item.id}>
            <BottomBarButtonSlot
              item={item}
              openMenu={openMenu}
              activateMenu={activateMenu}
              openContextMenu={openContextMenu}
              contextMenuOpen={contextMenuState?.itemId === item.id}
            />
          </React.Fragment>
        )
      })}
      {props.right}
    </>
  )

  const activeItem = items.find((item) => item.id === openMenu)
  // The open item's level portals its overlay into this host element.
  const activeOverlay = activeItem?.hasOverlay ? (
    <div ref={overlayHostRef} className="contents" />
  ) : undefined
  const contextMenuItem = contextMenuState
    ? items.find((item) => item.id === contextMenuState.itemId)
    : undefined

  return (
    <>
      <Frame
        className={props.className}
        bottomBar={{
          className: 'viewer-bottom-bar px-1',
          left,
          right,
        }}
        overlay={activeOverlay}
        overlayLabel={
          typeof activeItem?.menuLabel === 'string'
            ? activeItem.menuLabel
            : activeItem?.id
        }
        onCloseOverlay={dismissMenu}
      >
        {props.children}
      </Frame>
      <BottomBarContextMenu
        item={contextMenuItem}
        state={contextMenuState}
        setOpenMenu={setOpenMenu ?? (() => {})}
        onClose={closeContextMenu}
        returnFocusRef={contextMenuTriggerRef}
      />
    </>
  )
}
