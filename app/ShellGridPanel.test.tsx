import type { ReactNode } from 'react'
import { afterEach, beforeEach, describe, expect, it, vi } from 'vitest'
import {
  cleanup,
  fireEvent,
  render,
  screen,
  waitFor,
} from '@testing-library/react'

import { ShellGridPanel } from './ShellGridPanel.js'
import { ShellTabsProvider } from './ShellTabContext.js'
import {
  installShellTabTestBrowser,
  seedShellTabs,
} from './ShellTabTestHarness.js'
import type { ShellDocumentEntry } from './ShellDocumentEntry.js'
const continuationEntry: ShellDocumentEntry = {
  kind: 'continuation',
  path: '/',
  params: {},
  incarnation: 'test-document',
}

vi.mock('@s4wave/web/frame/bottom-bar-root.js', () => ({
  BottomBarRoot: ({ children }: { children: ReactNode }) => <>{children}</>,
}))

vi.mock('@s4wave/web/state/index.js', async () => {
  const [React, actual] = await Promise.all([
    import('react'),
    vi.importActual<typeof import('@s4wave/web/state/index.js')>(
      '@s4wave/web/state/index.js',
    ),
  ])
  return {
    ...actual,
    StateNamespaceProvider: ({
      children,
    }: {
      children: ReactNode
      namespace?: string[]
    }) => <>{children}</>,
    useStateAtom: <T,>(_: unknown, __: string, initialValue: T) =>
      React.useState(initialValue),
  }
})

vi.mock('./routes/AppRoutes.js', async () => {
  const [{ useHistory }, { useTabId }, { useNavigate, usePath }] =
    await Promise.all([
      import('@s4wave/web/router/history-router-context.js'),
      import('@s4wave/web/object/tab-context.js'),
      import('@s4wave/web/router/router-context.js'),
    ])

  function MockAppRoutes() {
    const history = useHistory()
    const navigate = useNavigate()
    const path = usePath()
    const tabId = useTabId()

    return (
      <div>
        <span data-testid="path">{path}</span>
        <span data-testid="tab-id">{tabId ?? ''}</span>
        <span data-testid="can-go-back">
          {history?.canGoBack ? 'true' : 'false'}
        </span>
        <button onClick={() => navigate({ path: '/docs' })} type="button">
          Docs
        </button>
        <button onClick={() => history?.goBack()} type="button">
          Back
        </button>
      </div>
    )
  }

  return { AppRoutes: MockAppRoutes }
})

describe('ShellGridPanel', () => {
  let restoreTestBrowser: (() => void) | undefined

  beforeEach(() => {
    restoreTestBrowser = installShellTabTestBrowser()
  })

  afterEach(() => {
    cleanup()
    localStorage.clear()
    sessionStorage.clear()
    window.location.hash = ''
    restoreTestBrowser?.()
    restoreTestBrowser = undefined
  })

  it('reuses the shared app routes and keeps navigation and back history inside the grid panel', async () => {
    seedShellTabs([{ id: 'tab-1', name: 'Home', path: '/' }])

    render(
      <ShellTabsProvider entry={continuationEntry}>
        <ShellGridPanel tabId="tab-1" />
      </ShellTabsProvider>,
    )

    expect(screen.getByTestId('path').textContent).toBe('/')
    expect(screen.getByTestId('tab-id').textContent).toBe('tab-1')
    expect(screen.getByTestId('can-go-back').textContent).toBe('false')

    fireEvent.click(screen.getByRole('button', { name: 'Docs' }))

    expect(screen.getByTestId('path').textContent).toBe('/docs')
    expect(screen.getByTestId('can-go-back').textContent).toBe('true')
    expect(window.location.hash).toBe('')

    fireEvent.click(screen.getByRole('button', { name: 'Back' }))

    await waitFor(() => {
      expect(screen.getByTestId('path').textContent).toBe('/')
    })
    expect(window.location.hash).toBe('')
  })
})
