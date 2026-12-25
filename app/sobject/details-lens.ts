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

// DETAILS_NAMESPACE and DETAILS_LENS_KEY address the Inspector's chosen lens
// within the Space's state.
export const DETAILS_NAMESPACE = ['details']
export const DETAILS_LENS_KEY = 'lens'

// SPACE_DETAILS_MENU is the bottom bar level whose menu is the Space's
// Inspector.
export const SPACE_DETAILS_MENU = 'sharedObject'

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
