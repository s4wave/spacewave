import type React from 'react'
import { createContext, use, useMemo } from 'react'

import { useIsStaticMode } from '@s4wave/app/prerender/static-context.js'
import { useTabId as useTabContextTabId } from '@s4wave/web/object/tab-context.js'

import type { ShellTab } from './shell-tab.js'
import type { BrowserShellTabsStoreError } from './BrowserShellTabsStore.js'

export interface ShellTabContextValue {
  tabId: string
}

export const ShellTabContext = createContext<ShellTabContextValue | null>(null)

export interface OpenShellTabOptions {
  afterTabId?: string
  select?: boolean
  focusExisting?: boolean
}

export interface AddShellTabOptions {
  afterTabId?: string
  select?: boolean
  onCommitted?: () => void
}

export type ActiveTabsetPathOpener = (
  path: string,
  options?: OpenShellTabOptions,
) => string | null

// SHELL_TAB_PATH_COMMITTED_EVENT fires after shared tab storage commits a path.
export const SHELL_TAB_PATH_COMMITTED_EVENT = 's4wave:shell-tab-path-committed'

export interface ShellTabsContextValue {
  tabs: ShellTab[]
  setTabs: React.Dispatch<React.SetStateAction<ShellTab[]>>
  activeTabId: string
  setActiveTabId: React.Dispatch<React.SetStateAction<string>>
  documentIncarnation: string
  openPathInNewTab: (path: string, options?: OpenShellTabOptions) => string
  openPathInActiveTabset: (
    path: string,
    options?: OpenShellTabOptions,
  ) => string
  registerActiveTabsetPathOpener: (opener: ActiveTabsetPathOpener) => () => void
  addShellTab: (tab: ShellTab, options?: AddShellTabOptions) => string
  selectShellTab: (tabId: string) => void
  retainShellTabs: (tabIds: Set<string>, fallbackActiveTabId?: string) => void
  closeShellTab: (tabId: string) => void
  resetShellTabs: () => void
  updateTabPath: (
    tabId: string,
    path: string,
    onCommitted?: () => void,
  ) => Promise<boolean>
  updateTabName: (tabId: string, customName: string) => void
  updateTabAutoName: (tabId: string, name: string) => void
  renamingTabId: string | null
  startRenaming: (tabId: string) => void
  stopRenaming: () => void
  mutationError: BrowserShellTabsStoreError | null
}

export const ShellTabsContext = createContext<ShellTabsContextValue | null>(
  null,
)

export function useTabId(): string | null {
  return use(ShellTabContext)?.tabId ?? null
}

export function useIsTabActive(): boolean {
  const isStatic = useIsStaticMode()
  const shellTabId = use(ShellTabContext)?.tabId
  const tabContextTabId = useTabContextTabId()
  const tabId = shellTabId ?? tabContextTabId
  const tabsContext = use(ShellTabsContext)
  if (isStatic) return true
  if (!tabId || !tabsContext) return true
  return tabsContext.activeTabId === tabId
}

export function useShellTabs(): ShellTabsContextValue {
  const context = use(ShellTabsContext)
  if (!context) {
    throw new Error('useShellTabs must be used within a ShellTabsProvider')
  }
  return context
}

// useShellTabsIfPresent returns the shell tabs, or null outside a
// ShellTabsProvider, for code that also runs without a tab strip.
export function useShellTabsIfPresent(): ShellTabsContextValue | null {
  return use(ShellTabsContext)
}

// useCloseOwnTab returns a press that closes the tab the caller renders in. It
// returns undefined outside a tab, and in the only tab, where closing would
// drop the person at the account list.
export function useCloseOwnTab(): (() => void) | undefined {
  const tabId = useTabId()
  const shellTabs = useShellTabsIfPresent()
  const closeShellTab = shellTabs?.closeShellTab
  const canClose = !!tabId && (shellTabs?.tabs.length ?? 0) > 1
  return useMemo(
    () => (canClose && closeShellTab ? () => closeShellTab(tabId) : undefined),
    [canClose, closeShellTab, tabId],
  )
}
