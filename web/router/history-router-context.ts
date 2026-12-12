import { createContext, use } from 'react'
import type { To } from './router-context.js'

// HistoryContextType provides history navigation controls.
export interface HistoryContextType {
  canGoBack: boolean
  canGoForward: boolean
  enterFlow: (key: string) => void
  exitFlow: (key: string) => void
  goBack: () => void
  goForward: () => void
}

// HistoryContext carries history navigation controls inside HistoryRouter.
export const HistoryContext = createContext<HistoryContextType | null>(null)

// LocalNavigation identifies a path within the current nested router.
export interface LocalNavigation {
  path: string
  navigation: 'local'
}

// localNavigation marks a path as local to the current nested router.
export function localNavigation(to: Pick<To, 'path'>): LocalNavigation {
  return { ...to, navigation: 'local' }
}

// WorldObjectNavigation identifies another object in the viewer's World.
//
// The viewer's host opens objectKey at path. A viewer in a nested World
// stays in that World, so it can link to its siblings without knowing where
// the host mounted it.
export interface WorldObjectNavigation {
  path: string
  objectKey: string
}

// worldObjectNavigation targets objectKey, optionally at a path inside its viewer.
export function worldObjectNavigation(
  objectKey: string,
  path = '',
): WorldObjectNavigation {
  return { path, objectKey }
}

// isWorldObjectNavigation reports whether a target opens another World object.
export function isWorldObjectNavigation(
  to: To,
): to is To & WorldObjectNavigation {
  return typeof (to as Partial<WorldObjectNavigation>).objectKey === 'string'
}

// LocalHistoryNavigation identifies a target restored from this router's private stack.
export interface LocalHistoryNavigation extends To {
  history: 'local'
}

// isLocalNavigation reports whether a target stays within the current nested router.
export function isLocalNavigation(
  to: To,
): to is LocalNavigation | LocalHistoryNavigation {
  const target = to as Partial<LocalNavigation & LocalHistoryNavigation>
  return target.navigation === 'local' || target.history === 'local'
}

// isLocalHistoryNavigation reports whether navigation restores private router history.
export function isLocalHistoryNavigation(to: To): to is LocalHistoryNavigation {
  return (to as Partial<LocalHistoryNavigation>).history === 'local'
}

// useHistory returns history navigation controls, or null if not within a HistoryRouter.
export function useHistory(): HistoryContextType | null {
  return use(HistoryContext)
}
