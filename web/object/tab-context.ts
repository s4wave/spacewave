import { createContext, use } from 'react'
import type {
  AddTabRequest,
  AddTabResponse,
  NavigateTabResponse,
  ReplaceTabRequest,
  ReplaceTabResponse,
} from '@s4wave/sdk/layout/layout.pb.js'

export type ReplaceCurrentTabRequest = Omit<ReplaceTabRequest, 'tabId'>

// TabContextValue provides tab operations to descendant components.
// Both BaseLayout (FlexLayout) and ShellTabs provide this context
// with their own implementations.
export interface TabContextValue {
  // tabId is the unique identifier of the current tab.
  tabId: string
  // addTab adds a new tab to the layout.
  addTab: (request: AddTabRequest) => Promise<AddTabResponse>
  // navigateTab navigates the current tab to a new path.
  navigateTab: (path: string) => Promise<NavigateTabResponse>
  // replaceTab replaces the current tab payload without moving the tab.
  replaceTab?: (
    request: ReplaceCurrentTabRequest,
  ) => Promise<ReplaceTabResponse>
  // isObjectLayout is true when the context is provided by an ObjectLayout tab.
  isObjectLayout?: boolean
  // nameTab names the tab after the stored name of the object objectKey. The
  // host ignores an object the tab does not show and keeps a name the user
  // gave the tab. An empty objectKey names a tab that shows the Space itself.
  nameTab?: (objectKey: string, name: string) => void
}

// TabContext carries the active tab operations for descendant components.
export const TabContext = createContext<TabContextValue | null>(null)

// useTabContext returns the tab context, or null if not inside a tab.
export function useTabContext(): TabContextValue | null {
  return use(TabContext)
}

// useTabId returns the current tab ID from TabContext.
export function useTabId(): string | null {
  return use(TabContext)?.tabId ?? null
}
