import React, { use, useCallback, useEffect, useMemo } from 'react'
import { createPortal } from 'react-dom'
import { joinPath } from '@aptre/bldr'

import { useAppRoutePath } from '@s4wave/web/router/app-router-context.js'
import { RouterContext, type To } from '@s4wave/web/router/router-context.js'
import {
  BottomBarContext,
  BottomBarContextValue,
  type BottomBarContextMenuItem,
  type BottomBarItem,
  useBottomBarOpenMenu,
  useBottomBarOverlayHost,
} from './bottom-bar-context.js'

// BottomBarLevelRoute is the route a level returns to from its breadcrumb.
// levelPath is the level's own path and currentPath the path shown now, both
// in the router that navigate drives. appPath is the app route that opens the
// level in its own tab; a level without one cannot be dragged out.
export interface BottomBarLevelRoute {
  levelPath: string
  currentPath: string
  navigate: (to: To) => void
  appPath?: string
}

// useLevelRoute returns the route a level returns to. By default it is the
// enclosing wildcard route: the joined parent paths of the router context the
// level renders in, which is also its app path when that router is the app
// router. An explicit route replaces it, and null gives the level no route, as
// for a level outside any router.
function useLevelRoute(
  route: BottomBarLevelRoute | null | undefined,
): BottomBarLevelRoute | null {
  const router = use(RouterContext)
  const parentPaths = router?.parentPaths
  const levelPath = useMemo(
    () => (parentPaths ? joinPath(parentPaths, true) : ''),
    [parentPaths],
  )
  const appPath = useAppRoutePath(levelPath)
  if (route !== undefined) return route
  if (!router) return null
  return {
    levelPath,
    currentPath: router.path,
    navigate: router.navigate,
    appPath,
  }
}

export interface BottomBarLevelProps {
  id: string
  button: (
    selected: boolean,
    onClick: () => void,
    className?: string,
  ) => React.ReactNode
  // overlay renders in the frame while this level's menu is open. It is part
  // of this level's tree, so it reads this level's state and contexts.
  overlay?: React.ReactNode
  menuLabel?: React.ReactNode
  contextMenuLabel?: string
  contextMenuItems?: readonly BottomBarContextMenuItem[]
  // route overrides the route the level returns to from its breadcrumb. Leave
  // it unset to use the enclosing router route; null disables the return.
  route?: BottomBarLevelRoute | null
  position?: 'left' | 'right'
  children: React.ReactNode
}

export function BottomBarLevel({
  id,
  button,
  overlay,
  menuLabel,
  contextMenuLabel,
  contextMenuItems,
  route,
  position,
  children,
}: BottomBarLevelProps) {
  const parent = use(BottomBarContext)
  const depth = parent ? parent.depth + 1 : 1

  const registerItem = parent?.registerItem
  const unregisterItem = parent?.unregisterItem

  // Return to this level only when the view is below it: at the level's own
  // path the breadcrumb would do nothing, so the frame draws it inert.
  const levelRoute = useLevelRoute(route)
  const levelPath = levelRoute?.levelPath
  const atLevel =
    !levelRoute ||
    joinPath([levelRoute.currentPath], true) ===
      joinPath([levelRoute.levelPath], true)
  const navigate = levelRoute?.navigate
  const returnTo = useCallback(() => {
    if (navigate && levelPath !== undefined) navigate({ path: levelPath })
  }, [navigate, levelPath])
  const returnToLevel = atLevel ? undefined : returnTo
  const appPath = levelRoute?.appPath

  // The item changes only when something the frame renders changes.
  const hasOverlay = overlay !== undefined
  const item = useMemo<BottomBarItem>(
    () => ({
      id,
      depth,
      button,
      hasOverlay,
      menuLabel,
      contextMenuLabel,
      contextMenuItems,
      returnToLevel,
      appPath,
      position,
    }),
    [
      id,
      depth,
      button,
      hasOverlay,
      menuLabel,
      contextMenuLabel,
      contextMenuItems,
      returnToLevel,
      appPath,
      position,
    ],
  )

  useEffect(() => {
    if (!registerItem) {
      console.warn(
        'BottomBarLevel must be used inside a BottomBarRoot provider',
      )
      return
    }

    registerItem(item)
  }, [item, registerItem])

  useEffect(() => {
    if (!unregisterItem) return
    return () => {
      unregisterItem(id)
    }
  }, [id, unregisterItem])

  const value: BottomBarContextValue = useMemo(
    () => ({
      parent,
      depth,
      registerItem: parent?.registerItem ?? (() => {}),
      unregisterItem: parent?.unregisterItem ?? (() => {}),
      getRoot: parent?.getRoot ?? (() => null),
    }),
    [parent, depth],
  )

  // Portal the overlay into the frame while this level's menu is open.
  const openMenu = useBottomBarOpenMenu()
  const overlayHost = useBottomBarOverlayHost()
  const portal =
    hasOverlay && openMenu === id && overlayHost
      ? createPortal(overlay, overlayHost)
      : null

  return (
    <>
      {portal}
      <BottomBarContext.Provider value={value}>
        {children}
      </BottomBarContext.Provider>
    </>
  )
}
