import { createContext, use } from 'react'
import { useIsStaticMode } from '@s4wave/app/prerender/static-context.js'

// ShellContextValue provides shell-level state to descendant components.
export interface ShellContextValue {
  isGridMode: boolean
}

// ShellContext carries shell-level mode state for descendant components.
export const ShellContext = createContext<ShellContextValue | null>(null)

// useShell returns the shell context.
export function useShell(): ShellContextValue {
  const context = use(ShellContext)
  if (!context) {
    throw new Error('useShell must be used within a ShellProvider')
  }
  return context
}

// useIsGridMode returns whether the shell is in grid mode.
// Returns false in static prerender mode.
export function useIsGridMode(): boolean {
  const isStatic = useIsStaticMode()
  const context = use(ShellContext)
  if (isStatic) return false
  return context?.isGridMode ?? false
}
