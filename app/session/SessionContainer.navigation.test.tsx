import { useState, type ReactNode } from 'react'
import { cleanup, render, screen } from '@testing-library/react'
import { afterEach, describe, expect, it, vi } from 'vitest'

import {
  Route,
  RouterProvider,
  Routes,
  type To,
} from '@s4wave/web/router/router.js'
import { resolvePath } from '@s4wave/web/router/router-context.js'

import { SessionContainer } from './SessionContainer.js'

// The router, Redirect and the Session route table stay real. Only the chrome
// and pages around them are replaced.
vi.mock('@s4wave/web/hooks/useRootResource.js', () => ({
  useRootResource: () => ({ value: null }),
}))

vi.mock('@aptre/bldr-sdk/hooks/useStreamingResource.js', () => ({
  useStreamingResource: () => ({ value: null }),
}))

vi.mock('@s4wave/web/hooks/useSessionInfo.js', () => ({
  useSessionInfo: () => ({ peerId: 'peer-id' }),
}))

vi.mock('@s4wave/web/contexts/resource-contexts.js', () => ({
  SessionContext: {
    Provider: ({ children }: { children?: ReactNode }) => <>{children}</>,
    useContext: () => ({ value: null }),
  },
  useSessionIndex: () => 7,
  useSessionNavigate: () => () => {},
}))

vi.mock('@s4wave/web/frame/bottom-bar-level.js', () => ({
  BottomBarLevel: ({ children }: { children?: ReactNode }) => <>{children}</>,
}))

vi.mock('@s4wave/app/provider/local/LocalSessionContent.js', () => ({
  LocalSessionContent: ({ children }: { children?: ReactNode }) => (
    <>{children}</>
  ),
}))

vi.mock('./SessionCommands.js', () => ({
  SessionCommands: () => null,
}))

vi.mock('./dashboard/SessionDetails.js', () => ({
  SessionDetails: () => null,
}))

vi.mock('./SessionDashboardContainer.js', () => ({
  SessionDashboardContainer: () => null,
}))

vi.mock('./SessionSharedObjectContainer.js', () => ({
  SessionSharedObjectContainer: () => null,
}))

vi.mock('./storage/StorageHealthPage.js', () => ({
  StorageHealthPage: () => <h1>Storage page</h1>,
}))

// AppHarness mounts the Session under the /u/:sessionIndex/* route, with
// a landing page for every path outside a Session.
function AppHarness({ initialPath }: { initialPath: string }) {
  const [path, setPath] = useState(initialPath)
  const handleNavigate = (to: To) => setPath((curr) => resolvePath(curr, to))
  return (
    <RouterProvider path={path} onNavigate={handleNavigate}>
      <output data-testid="path">{path}</output>
      <Routes fullPath>
        <Route path="/u/:sessionIndex/*">
          <SessionContainer
            sessionResource={{
              value: null,
              loading: false,
              error: null,
              retry: () => {},
            }}
            metadata={{ providerId: 'local', displayName: 'Local Session' }}
          />
        </Route>
        <Route path="*">
          <h1>Landing page</h1>
        </Route>
      </Routes>
    </RouterProvider>
  )
}

describe('SessionContainer navigation', () => {
  afterEach(cleanup)

  it('redirects /settings to the storage page inside the same session', async () => {
    render(<AppHarness initialPath="/u/7/settings" />)

    expect(
      await screen.findByRole('heading', { name: 'Storage page' }),
    ).toBeTruthy()
    expect(screen.getByTestId('path').textContent).toBe('/u/7/settings/storage')
  })
})
