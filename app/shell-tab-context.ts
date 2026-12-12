import type React from 'react'
import { createContext, use } from 'react'

import { useIsStaticMode } from '@s4wave/app/prerender/static-context.js'
import { useTabId as useTabContextTabId } from '@s4wave/web/object/tab-context.js'

import {
  DEFAULT_HOME_TAB,
  generateTabId,
  getTabNameFromPath,
  type ShellTab,
} from './shell-tab.js'
import type { BrowserShellTabsStoreError } from './BrowserShellTabsStore.js'

export interface ShellTabContextValue {
  tabId: string
}

export const ShellTabContext = createContext<ShellTabContextValue | null>(null)

export interface ShellTabsState {
  tabs: ShellTab[]
  activeTabId: string
}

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

export function useShellTab(): ShellTabContextValue | null {
  return use(ShellTabContext)
}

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

export function getTabById(
  tabs: ShellTab[],
  tabId: string,
): ShellTab | undefined {
  return tabs.find((tab) => tab.id === tabId)
}

export function addTab(
  tabs: ShellTab[],
  path: string,
  afterTabId?: string,
): { tabs: ShellTab[]; newTab: ShellTab } {
  const newTab: ShellTab = {
    id: generateTabId(),
    name: getTabNameFromPath(path),
    path,
  }
  const index = afterTabId ? tabs.findIndex((tab) => tab.id === afterTabId) : -1
  if (index >= 0) {
    const nextTabs = [...tabs]
    nextTabs.splice(index + 1, 0, newTab)
    return { tabs: nextTabs, newTab }
  }
  return { tabs: [...tabs, newTab], newTab }
}

export { DEFAULT_HOME_TAB }
