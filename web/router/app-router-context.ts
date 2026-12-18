import { createContext, use } from 'react'
import { joinPath } from '@aptre/bldr'

import { RouterContext, type To } from './router-context.js'

// AppRouterContext carries the navigate function of the router whose paths
// are app routes, such as a shell tab's router. Route scopes below a router
// share its navigate, so a router context with this navigate reads its paths
// in the app route space and those paths open in another tab. A nested router,
// such as an object viewer's, has its own navigate and viewer-local paths.
export const AppRouterContext = createContext<((to: To) => void) | null>(null)

// useAppRoutePath returns path as an absolute app route when the enclosing
// router is the app router, or undefined when path is local to a nested
// router or no app router is marked.
export function useAppRoutePath(path: string): string | undefined {
  const router = use(RouterContext)
  const appNavigate = use(AppRouterContext)
  if (!router || !appNavigate || router.navigate !== appNavigate) {
    return undefined
  }
  return joinPath([path], true)
}
