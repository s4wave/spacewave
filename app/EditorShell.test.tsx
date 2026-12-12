import { Window } from 'happy-dom'
import type { ReactNode } from 'react'
import { afterEach, beforeEach, describe, expect, it, vi } from 'vitest'
import { cleanup, render, screen, waitFor } from '@testing-library/react'

import { EditorShell } from './EditorShell.js'

interface MockSession {
  id: string
}

interface MockMountSessionResult {
  session: MockSession
}

interface MockRootResource {
  mountSessionByIdx: (
    request: { sessionIdx: number },
    signal?: AbortSignal,
  ) => Promise<MockMountSessionResult>
}

interface MockResource {
  value: unknown
  loading: boolean
  error: Error | null
}

const h = vi.hoisted(() => {
  const session = { id: 'session-1' }
  const mountSessionByIdx = vi.fn<MockRootResource['mountSessionByIdx']>()
  return {
    appPath: '/',
    currentSessionResource: null as MockResource | null,
    mountedSessionResource: {
      value: session,
      loading: false,
      error: null,
    },
    emptySessionResource: {
      value: null,
      loading: false,
      error: null,
    },
    mountSessionByIdx,
    rootResource: {
      value: { id: 1, released: false, mountSessionByIdx },
      loading: false,
      error: null,
      retry: () => {},
    },
    setOpenMenu: vi.fn(),
    shellTabs: {
      tabs: [{ id: 'tab-active', name: 'Home', path: '/' }],
      activeTabId: 'tab-active',
    },
    session,
    sessionProviderResources: [] as MockResource[],
  }
})

if (typeof document === 'undefined') {
  const happyDomWindow = new Window({ url: 'http://localhost/' })

  Object.defineProperties(globalThis, {
    window: { value: happyDomWindow, configurable: true },
    document: { value: happyDomWindow.document, configurable: true },
    HTMLElement: { value: happyDomWindow.HTMLElement, configurable: true },
    Element: { value: happyDomWindow.Element, configurable: true },
    Node: { value: happyDomWindow.Node, configurable: true },
    Text: { value: happyDomWindow.Text, configurable: true },
    DocumentFragment: {
      value: happyDomWindow.DocumentFragment,
      configurable: true,
    },
    SVGElement: { value: happyDomWindow.SVGElement, configurable: true },
    AbortController: {
      value: happyDomWindow.AbortController,
      configurable: true,
    },
    AbortSignal: { value: happyDomWindow.AbortSignal, configurable: true },
    Event: { value: happyDomWindow.Event, configurable: true },
    CustomEvent: { value: happyDomWindow.CustomEvent, configurable: true },
    KeyboardEvent: { value: happyDomWindow.KeyboardEvent, configurable: true },
    MouseEvent: { value: happyDomWindow.MouseEvent, configurable: true },
    FocusEvent: { value: happyDomWindow.FocusEvent, configurable: true },
    MutationObserver: {
      value: happyDomWindow.MutationObserver,
      configurable: true,
    },
    navigator: { value: happyDomWindow.navigator, configurable: true },
  })
}

vi.mock('@s4wave/web/router/app-path.js', async (importOriginal) => ({
  ...(await importOriginal<typeof import('@s4wave/web/router/app-path.js')>()),
  getAppPath: () => h.appPath,
  getAppNavigation: () => ({ path: h.appPath, params: {} }),
}))
vi.mock('@s4wave/web/state/persist-store.js', async (importOriginal) => ({
  ...(await importOriginal<
    typeof import('@s4wave/web/state/persist-store.js')
  >()),
  useStateAtom: <T,>(_: unknown, __: string, initialValue: T) => [
    initialValue,
    h.setOpenMenu,
  ],
  useStateNamespace: (parts: string[]) => parts,
}))

vi.mock('@s4wave/web/hooks/useRootResource.js', () => ({
  useRootResource: () => h.rootResource,
}))

vi.mock('@s4wave/app/hooks/useSessionMetadata.js', () => ({
  useSessionMetadata: () => null,
}))

vi.mock('@s4wave/web/contexts/resource-contexts.js', () => ({
  SessionContext: {
    Provider: ({
      children,
      resource,
    }: {
      children?: ReactNode
      resource: MockResource
    }) => {
      h.currentSessionResource = resource
      h.sessionProviderResources.push(resource)
      return children
    },
    useContext: () => h.currentSessionResource,
  },
}))

vi.mock('@s4wave/web/frame/bottom-bar-root.js', () => ({
  BottomBarRoot: ({ children }: { children?: ReactNode }) => <>{children}</>,
}))

vi.mock('@s4wave/web/router/HashRouter.js', () => ({
  HashRouter: ({ children }: { children?: ReactNode }) => <>{children}</>,
}))

vi.mock('@s4wave/web/router/router.js', () => ({
  Route: ({ children }: { children?: ReactNode }) => <>{children}</>,
  Routes: ({ children }: { children?: ReactNode }) => <>{children}</>,
}))

vi.mock('@s4wave/web/router/NavigatePath.js', () => ({
  NavigatePath: () => null,
}))

vi.mock('@s4wave/web/command/FocusContext.js', () => ({
  ShellTabFocusContextProvider: ({ children }: { children?: ReactNode }) => (
    <>{children}</>
  ),
}))

vi.mock('@s4wave/web/command/KeyDispatcher.js', () => ({
  KeyDispatcher: ({ children }: { children?: ReactNode }) => <>{children}</>,
}))

vi.mock('@s4wave/web/command/CommandPalette.js', () => ({
  CommandPalette: () => {
    const sessionResource = h.currentSessionResource
    const session = sessionResource?.value as MockSession | null | undefined
    return (
      <div data-testid="command-palette-session">
        {session?.id ?? 'no-session'}
      </div>
    )
  },
}))

vi.mock('@s4wave/web/command/WhichKeyPanel.js', () => ({
  WhichKeyPanel: () => null,
}))

vi.mock('@s4wave/app/BuiltinCommands.js', () => ({
  BuiltinCommands: () => null,
}))

vi.mock('@s4wave/app/DebugCommands.js', () => ({
  DebugCommands: () => null,
}))

vi.mock('@s4wave/web/object/TabContext.js', () => ({
  TabContextProvider: ({ children }: { children?: ReactNode }) => (
    <>{children}</>
  ),
}))

vi.mock('./ShellContext.js', () => ({
  ShellProvider: ({ children }: { children?: ReactNode }) => <>{children}</>,
}))

vi.mock('./ShellFlexLayout.js', () => ({
  ShellTabStrip: ({ children }: { children?: ReactNode }) => (
    <div data-testid="shell-overlay">{children}</div>
  ),
}))

vi.mock('./ShellGridLayout.js', () => ({
  ShellGridLayout: () => <div data-testid="grid-layout" />,
}))

vi.mock('./ShellMenuBar.js', () => ({
  ShellMenuBar: () => <div data-testid="shell-menu-bar" />,
}))

vi.mock('./ShellTabContext.js', () => ({
  ShellTabsProvider: ({ children }: { children?: ReactNode }) => (
    <>{children}</>
  ),
  ShellTabStateProvider: ({ children }: { children?: ReactNode }) => (
    <>{children}</>
  ),
}))

vi.mock('./shell-tab-context.js', () => ({
  useShellTabs: () => h.shellTabs,
}))

function setActiveTabPath(path: string) {
  h.shellTabs = {
    tabs: [{ id: 'tab-active', name: 'Active', path }],
    activeTabId: 'tab-active',
  }
}

describe('EditorShell command session scope', () => {
  beforeEach(() => {
    // Reset the active tab and session resource fixtures.
    h.appPath = '/'
    h.currentSessionResource = null
    h.mountSessionByIdx.mockReset()
    h.mountSessionByIdx.mockResolvedValue({ session: h.session })
    h.sessionProviderResources = []
    h.setOpenMenu.mockReset()
    h.shellTabs = {
      tabs: [{ id: 'tab-active', name: 'Home', path: '/' }],
      activeTabId: 'tab-active',
    }
  })

  afterEach(() => {
    cleanup()
  })

  it('mounts the active /u session for shell-level command UI', async () => {
    // Render command UI for a tab that references a session.
    setActiveTabPath('/u/1/settings/keybindings')
    render(<EditorShell />)

    // The command session scope provides the mounted session resource.
    await waitFor(() =>
      expect(h.sessionProviderResources.at(-1)).toMatchObject(
        h.mountedSessionResource,
      ),
    )
    expect(h.mountSessionByIdx).toHaveBeenCalledTimes(1)
    expect(h.mountSessionByIdx.mock.calls[0]?.[0]).toEqual({ sessionIdx: 1 })
  })

  it('does not mount a session for non-session shell tabs', () => {
    // Render command UI for a tab outside any session.
    setActiveTabPath('/settings/keybindings')
    render(<EditorShell />)

    // The command palette receives an empty resource without mounting a session.
    expect(h.mountSessionByIdx).not.toHaveBeenCalled()
    expect(h.sessionProviderResources.at(-1)).toMatchObject(
      h.emptySessionResource,
    )
    expect(screen.getByTestId('command-palette-session').textContent).toBe(
      'no-session',
    )
  })

  it('tracks the active Shell Tab route in the document title', async () => {
    // Check the title of the initial Home tab.
    const view = render(<EditorShell />)
    await waitFor(() => expect(document.title).toBe('Spacewave'))

    // Navigate the active tab to Pricing.
    h.shellTabs = {
      tabs: [{ id: 'tab-pricing', name: 'Pricing', path: '/pricing' }],
      activeTabId: 'tab-pricing',
    }
    view.rerender(<EditorShell />)

    // The document title follows the committed active tab.
    await waitFor(() => expect(document.title).toBe('Pricing - Spacewave'))
  })

  it('keeps the command menu mounted when the active tab enters or leaves a session', () => {
    // Retain the menu element before the watched tab path enters a session.
    setActiveTabPath('/quickstart/drive')
    const view = render(<EditorShell />)
    const menu = screen.getByTestId('shell-menu-bar')

    // Session changes update the command scope without replacing its menu.
    for (const path of ['/u/1', '/u/1/so/drive/-/files', '/u/2', '/']) {
      setActiveTabPath(path)
      view.rerender(<EditorShell />)
      expect(screen.getByTestId('shell-menu-bar')).toBe(menu)
    }
  })
})
