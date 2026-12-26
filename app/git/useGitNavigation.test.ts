import { afterEach, describe, expect, it, vi } from 'vitest'
import { cleanup, renderHook } from '@testing-library/react'

import { gitPath, parseViewerRoute, type RouteInfo } from './layout/route.js'
import { useGitNavigation } from './useGitNavigation.js'

afterEach(cleanup)

// open returns the navigation of a viewer at path, and where it went last.
function open(path: string) {
  const navigate = vi.fn<(path: string) => void>()
  const route: RouteInfo = parseViewerRoute(path)
  const { result } = renderHook(() =>
    useGitNavigation({
      route,
      effectiveRef: route.ref ?? 'main',
      displayPath: route.subpath,
      navigate,
      history: null,
    }),
  )
  return { nav: result.current, went: () => navigate.mock.lastCall?.[0] }
}

describe('useGitNavigation history', () => {
  it.each([
    [gitPath.tree('main', 'breads/rye.md'), '/commits/main/breads/rye.md'],
    [gitPath.tree('main', 'breads'), '/commits/main/breads'],
    [gitPath.workdir('breads/rye.md'), '/commits/main/breads/rye.md'],
    [gitPath.tree('main'), '/commits/main'],
    [gitPath.changes(), '/commits/main'],
  ])('opens the history of what %s shows', (path, want) => {
    const { nav, went } = open(path)
    nav.handleModeChange('log')
    expect(went()).toBe(want)
  })

  it('returns to the file, keeps it on another branch, and leaves it', () => {
    const { nav, went } = open(gitPath.commits('main', 'breads/rye.md'))
    nav.handleModeChange('files')
    expect(went()).toBe('/tree/main/breads/rye.md')
    nav.handleRefSelect('origin/holiday')
    expect(went()).toBe('/commits/origin:holiday/breads/rye.md')
    nav.openLog()
    expect(went()).toBe('/commits/main')
  })
})
