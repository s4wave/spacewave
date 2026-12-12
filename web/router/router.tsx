import {
  useCallback,
  useMemo,
  Fragment,
  isValidElement,
  ReactNode,
  FC,
  ReactElement,
  Children,
} from 'react'
import { useLatestRef } from '@aptre/bldr-react'

import {
  RouterContext,
  useRouter,
  type RouterContextType,
  type To,
} from './router-context.js'

export type { RouterContextType, To } from './router-context.js'

function decodeRoutePart(part: string): string {
  try {
    return decodeURIComponent(part)
  } catch {
    return part
  }
}

/**
 * matchRoute matches a route pattern against a path and extracts parameters.
 *
 * @param pattern - The route pattern, which may include parameters starting
 * with ':' and wildcard '*'.
 * @param path - The current path to match against.
 * @returns The extracted parameters if the pattern matches, or null if the
 * pattern doesn't match.
 */
const matchRoute = (
  pattern: string,
  path: string,
): { params: Record<string, string>; wildcardPath?: string } | null => {
  const trimSlashes = (p: string) => p.replace(/^\/+|\/+$/g, '')
  const parts = trimSlashes(pattern).split('/')
  const pathParts = trimSlashes(path).split('/')

  const params: Record<string, string> = {}

  let i = 0
  for (; i < parts.length; i++) {
    const patternPart = parts[i]
    const pathPart = pathParts[i]

    if (patternPart === '*') {
      // Wildcard matches the rest of the path.
      const wildcardPath = pathParts.slice(i).join('/')
      params['*'] = decodeRoutePart(wildcardPath)
      return { params, wildcardPath }
    }

    if (pathPart === undefined) {
      // The path is shorter than the pattern.
      return null
    }

    if (patternPart.startsWith(':')) {
      // Extract the parameter segment value.
      params[patternPart.slice(1)] = decodeRoutePart(pathPart)
    } else if (patternPart !== pathPart) {
      // Static segments do not match.
      return null
    }
  }

  if (i < pathParts.length) {
    // The path has extra segments not accounted for in the pattern.
    return null
  }

  return { params }
}

/**
 * RouterProvider provides the routing context to its children.
 *
 * @param children - The child components.
 * @param path - The current path.
 * @param onNavigate - Callback function when navigation occurs.
 */
export const RouterProvider: FC<{
  children: ReactNode
  path: string
  onNavigate: (to: To) => void
}> = ({ children, path, onNavigate }) => {
  const onNavigateRef = useLatestRef(onNavigate)

  const navigate = useCallback(
    (to: To) => {
      onNavigateRef.current(to)
    },
    [onNavigateRef],
  )

  const value = useMemo<RouterContextType>(
    () => ({
      path,
      params: {},
      navigate,
      parentPaths: [],
    }),
    [path, navigate],
  )

  return (
    <RouterContext.Provider value={value}>{children}</RouterContext.Provider>
  )
}

/**
 * Router initializes the router context.
 * This is a convenience wrapper around RouterProvider.
 */
export const Router: FC<{
  children: ReactNode
  path: string
  onNavigate: (to: To) => void
}> = ({ children, path, onNavigate }) => {
  return (
    <RouterProvider path={path} onNavigate={onNavigate}>
      {children}
    </RouterProvider>
  )
}

/**
 * RouteProps defines Route properties.
 */
interface RouteProps {
  /** path defines the path pattern for this route. */
  path: string
  /** children contains the children to render when this route matches. */
  children: ReactNode
}

// collectRoutes recursively flattens children into Route elements.
// Handles Fragments and wrapper elements whose props.children contain Routes.
function collectRoutes(children: ReactNode): ReactElement<RouteProps>[] {
  const result: ReactElement<RouteProps>[] = []
  for (const child of Children.toArray(children)) {
    if (!isValidElement(child)) continue
    if ((child.props as RouteProps).path !== undefined) {
      result.push(child as ReactElement<RouteProps>)
    } else if (
      child.type === Fragment ||
      (child.props as { children?: ReactNode }).children
    ) {
      result.push(
        ...collectRoutes((child.props as { children?: ReactNode }).children),
      )
    }
  }
  return result
}

/**
 * Routes renders the first child Route that matches the current path.
 *
 * @param children - An array of Route components.
 */
export const Routes: FC<{
  children: ReactNode
  path?: string
  fullPath?: boolean
}> = ({ children, path: pathProp, fullPath }) => {
  const router = useRouter()
  const effectivePath = fullPath
    ? (pathProp ?? router.path)
    : (router.wildcardPath ?? pathProp ?? router.path)

  const childElements = collectRoutes(children)
  for (const child of childElements) {
    const { path: routePattern, children } = child.props
    const match = matchRoute(routePattern, effectivePath)
    if (match) {
      const { params, wildcardPath } = match
      // Calculate the current path segment by removing the raw wildcard
      // portion, which has the same encoding as effectivePath.
      const currentPath = wildcardPath
        ? effectivePath.slice(0, -wildcardPath.length - 1) // -1 for the trailing slash
        : effectivePath

      return (
        <RouteScope
          router={router}
          params={params}
          wildcardPath={wildcardPath}
          parentPath={routePattern.endsWith('*') ? currentPath : undefined}
        >
          {children}
        </RouteScope>
      )
    }
  }

  return null // No route matched. Render nothing or a 'Not Found' component.
}

// RouteScope provides the router context of one matched route to its children.
function RouteScope({
  router,
  params,
  wildcardPath,
  parentPath,
  children,
}: {
  router: RouterContextType
  params: RouterContextType['params']
  wildcardPath: RouterContextType['wildcardPath']
  parentPath?: string
  children: ReactNode
}) {
  const value = useMemo(
    () => ({
      ...router,
      params,
      wildcardPath,
      parentPaths:
        parentPath === undefined
          ? router.parentPaths
          : [...router.parentPaths, parentPath],
    }),
    [router, params, wildcardPath, parentPath],
  )

  return (
    <RouterContext.Provider value={value}>{children}</RouterContext.Provider>
  )
}

/**
 * Route defines a route pattern and the children to render.
 * This component is not rendered directly.
 *
 * @param path - The route pattern.
 * @param children - The children to render when the route matches.
 */
export const Route: FC<RouteProps> = () => {
  // This component does not render anything itself.
  return null
}
