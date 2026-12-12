import { cleanPath, joinPath, splitPath } from '@aptre/bldr'
import { createContext, use } from 'react'

/**
 * RouterContextType defines the Router context.
 */
export interface RouterContextType {
  /** path is the current path. */
  path: string
  /** params contains the current route parameters. */
  params: Record<string, string>
  /** navigate is a function to navigate to a new path. */
  navigate: (to: To) => void
  /** parentPaths is an array of parent paths in the routing hierarchy. */
  parentPaths: string[]
  /**
   * wildcardPath is the raw (percent-encoded) remainder matched by the
   * enclosing wildcard route.
   * Nested Routes match against it so params are decoded exactly once.
   */
  wildcardPath?: string
}

/**
 * RouterContext provides the Router context.
 */
export const RouterContext = createContext<RouterContextType | null>(null)

/**
 * To defines a navigation destination.
 */
export interface To {
  /** path is the path to navigate to. */
  path: string
  /** replace indicates whether to replace the current history entry. */
  replace?: boolean
  /** params contains named hash parameters retained independently of
   * route matching. */
  params?: Record<string, string>
}

/**
 * resolvePath resolves a relative path to an absolute path based on the
 * current path.
 */
export const resolvePath = (current: string, to: To): string => {
  const toPath = to.path

  // Handle empty paths
  const { pathParts: currSegments } = splitPath(current)
  if (!toPath) {
    return cleanPath(joinPath([...currSegments], true))
  }

  const { pathParts: toSegments, isAbsolute: toAbsolute } = splitPath(toPath)
  if (toAbsolute) {
    return cleanPath(joinPath([...toSegments], true))
  }

  return cleanPath(joinPath([...currSegments, ...toSegments], true))
}

/**
 * useRouter is a hook to access the routing context.
 *
 * @returns The RouterContextType object containing path, params, and navigate.
 */
export const useRouter = (): RouterContextType => {
  const context = use(RouterContext)
  if (!context) {
    throw new Error('useRouter must be used within a RouterProvider')
  }
  return context
}

/**
 * useParams is a hook to access the route parameters.
 *
 * @returns An object containing the route parameters.
 */
export const useParams = (): Record<string, string> => {
  return useRouter().params
}

/**
 * usePath is a hook to access the current path.
 *
 * @returns The current path as a string.
 */
export const usePath = (): string => {
  return useRouter().path
}

/**
 * useNavigate is a hook to navigate to a new path.
 *
 * @returns A function that accepts a path to navigate to.
 */
export const useNavigate = (): ((to: To) => void) => {
  return useRouter().navigate
}

/**
 * useParentPaths is a hook to access the parent paths.
 *
 * @returns Array of parent paths in the routing hierarchy.
 */
export const useParentPaths = (): string[] => {
  return useRouter().parentPaths
}
