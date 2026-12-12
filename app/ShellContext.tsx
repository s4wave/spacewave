import { useMemo, type ReactNode } from 'react'

import { ShellContext } from './shell-context.js'

export type { ShellContextValue } from './shell-context.js'

// ShellProviderProps are the props for ShellProvider.
export interface ShellProviderProps {
  isGridMode: boolean
  children: ReactNode
}

// ShellProvider provides shell-level state to descendant components.
export function ShellProvider({ isGridMode, children }: ShellProviderProps) {
  const value = useMemo(() => ({ isGridMode }), [isGridMode])
  return <ShellContext.Provider value={value}>{children}</ShellContext.Provider>
}
