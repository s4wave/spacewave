import { afterEach, describe, expect, it, vi } from 'vitest'
import { cleanup, renderHook } from '@testing-library/react'
import type { ReactNode } from 'react'

import { isLocalNavigation } from '@s4wave/web/router/history-router-context.js'
import { RouterProvider } from '@s4wave/web/router/router.js'

import { gitPath, parseViewerRoute, useGitNavigate } from './route.js'

afterEach(() => {
  cleanup()
})

describe('gitPath', () => {
  it('builds paths parseViewerRoute reads back', () => {
    expect(parseViewerRoute(gitPath.tree('main', '/a/b'))).toMatchObject({
      mode: 'files',
      ref: 'main',
      subpath: '/a/b',
    })
    expect(parseViewerRoute(gitPath.tree('main', '/'))).toMatchObject({
      mode: 'files',
      ref: 'main',
      subpath: '/',
    })
    expect(parseViewerRoute(gitPath.workdir('src/x.ts'))).toMatchObject({
      mode: 'workdir',
      subpath: '/src/x.ts',
    })
    expect(parseViewerRoute(gitPath.workdir())).toMatchObject({
      mode: 'workdir',
      subpath: '/',
    })
    expect(parseViewerRoute(gitPath.changes()).mode).toBe('changes')
    expect(parseViewerRoute(gitPath.commits('main')).mode).toBe('log')
    expect(parseViewerRoute(gitPath.readme('main')).mode).toBe('readme')
    expect(parseViewerRoute(gitPath.commit('abc'))).toMatchObject({
      mode: 'commit',
      commitHash: 'abc',
    })
  })
})

describe('useGitNavigate', () => {
  // A viewer host sends unmarked absolute paths to the app router, so the
  // Changes view at /changes once left the worktree for the session root.
  it('marks every Git route local to the viewer', () => {
    const onNavigate = vi.fn()
    const wrapper = ({ children }: { children: ReactNode }) => (
      <RouterProvider path="/" onNavigate={onNavigate}>
        {children}
      </RouterProvider>
    )
    const { result } = renderHook(() => useGitNavigate(), { wrapper })

    result.current(gitPath.changes())
    result.current(gitPath.workdir('a.txt'))

    expect(onNavigate).toHaveBeenCalledTimes(2)
    for (const [to] of onNavigate.mock.calls) {
      expect(isLocalNavigation(to)).toBe(true)
    }
    expect(onNavigate.mock.calls[0][0].path).toBe('/changes')
  })
})
