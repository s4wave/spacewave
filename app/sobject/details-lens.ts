import { useCallback } from 'react'

import {
  useShellTabsIfPresent,
  useTabId,
} from '@s4wave/app/shell-tab-context.js'
import { useBottomBarSetOpenMenu } from '@s4wave/web/frame/bottom-bar-context.js'
import {
  useStateAtom,
  useStateNamespace,
} from '@s4wave/web/state/persist-store.js'

// SharedObjectLens is one of the Inspector's views of the shared object:
// its objects, its members, or its settings.
export type SharedObjectLens = 'objects' | 'members' | 'settings'

// SettingsAnchor names a settings section the Inspector can open at, or
// nothing to open at the top.
export type SettingsAnchor = '' | 'plugins'

// DETAILS_NAMESPACE and DETAILS_LENS_KEY address the Inspector's chosen lens
// within the Space's state.
export const DETAILS_NAMESPACE = ['details']
export const DETAILS_LENS_KEY = 'lens'

// SPACE_DETAILS_MENU is the bottom bar level whose menu is the Space's
// Inspector.
export const SPACE_DETAILS_MENU = 'sharedObject'

// useSharedObjectLens is the lens the Inspector of the surrounding Space shows.
export function useSharedObjectLens(initial: SharedObjectLens) {
  const ns = useStateNamespace(DETAILS_NAMESPACE)
  return useStateAtom<SharedObjectLens>(ns, DETAILS_LENS_KEY, initial)
}

// useSettingsAnchor is the settings section to scroll to. The section clears
// it once it has scrolled.
export function useSettingsAnchor() {
  const ns = useStateNamespace(DETAILS_NAMESPACE)
  return useStateAtom<SettingsAnchor>(ns, 'anchor', '')
}

// useOpenSharedObjectLens opens the Inspector of the surrounding Space on a
// lens, and on one section of the settings lens when the caller names it.
export function useOpenSharedObjectLens() {
  const setOpenMenu = useBottomBarSetOpenMenu()
  const [, setLens] = useSharedObjectLens('objects')
  const [, setAnchor] = useSettingsAnchor()
  return useCallback(
    (lens: SharedObjectLens, anchor: SettingsAnchor = '') => {
      setLens(lens)
      setAnchor(anchor)
      setOpenMenu?.(SPACE_DETAILS_MENU)
    },
    [setAnchor, setLens, setOpenMenu],
  )
}

// spaceStateNamespace is where a tab keeps its state of one Space.
export function spaceStateNamespace(spaceId: string): string[] {
  return spaceId ? ['space', spaceId] : []
}

// useOpenSpaceSettings returns a callback that opens the Inspector of the
// Space spaceId at its settings, in front of any other tab. The caller renders
// above the Space, so it addresses the Space's state itself.
export function useOpenSpaceSettings(spaceId: string): () => void {
  const setOpenMenu = useBottomBarSetOpenMenu()
  const tabId = useTabId()
  const selectShellTab = useShellTabsIfPresent()?.selectShellTab
  const ns = useStateNamespace([
    ...spaceStateNamespace(spaceId),
    ...DETAILS_NAMESPACE,
  ])
  const [, setLens] = useStateAtom<SharedObjectLens>(
    ns,
    DETAILS_LENS_KEY,
    'objects',
  )
  return useCallback(() => {
    if (tabId) selectShellTab?.(tabId)
    setLens('settings')
    setOpenMenu?.(SPACE_DETAILS_MENU)
  }, [selectShellTab, setLens, setOpenMenu, tabId])
}
