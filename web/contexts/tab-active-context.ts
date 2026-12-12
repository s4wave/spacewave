import { createContext, use } from 'react'

// TabActiveContext provides whether the current tab is active.
// The app layer populates this. web/ components consume it via
// useIsTabActive(). The default value is true (when no provider is present).
export const TabActiveContext = createContext<boolean>(true)

// useIsTabActive returns whether the current tab is active.
// The hook returns true if no TabActiveProvider is present (safe default).
export function useIsTabActive(): boolean {
  return use(TabActiveContext)
}
