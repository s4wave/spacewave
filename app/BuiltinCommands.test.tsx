import { afterEach, beforeEach, describe, expect, it, vi } from 'vitest'
import { act, cleanup, render, waitFor } from '@testing-library/react'

import { BuiltinCommands } from './BuiltinCommands.js'

interface RegisteredCommand {
  commandId: string
  label: string
  keybinding?: string
  menuPath?: string
  menuGroup?: number
  menuOrder?: number
  active?: boolean
  enabled?: boolean
  handler: (args: Record<string, string>) => void
}

interface ShellTabOpenOptions {
  afterTabId: string
  focusExisting: boolean
}

interface BuiltinCommandMocks {
  isDesktop: boolean
  commands: RegisteredCommand[]
  quitDesktopRuntime: () => Promise<void>
  addRootAlias: () => void
  resetShellTabs: () => void
  openPathInActiveTabset: (path: string, opts: ShellTabOpenOptions) => void
  appPath: string
  setAppPath: (path: string) => void
  closeShellTab: (tabId: string) => void
  tabs: { id: string; path: string }[]
  cheatSheets: CheatSheetProps[]
}

interface CheatSheetProps {
  open: boolean
  onCustomize: () => void
}

let builtinCommandMocks: BuiltinCommandMocks

vi.mock('@aptre/bldr', () => ({
  get isDesktop() {
    return builtinCommandMocks.isDesktop
  },
  quitDesktopRuntime: () => builtinCommandMocks.quitDesktopRuntime(),
}))

vi.mock('@s4wave/web/command/useCommand.js', () => ({
  useCommand: (opts: RegisteredCommand) => {
    builtinCommandMocks.commands.push(opts)
  },
}))

vi.mock('@s4wave/web/command/ShortcutsCheatSheet.js', () => ({
  ShortcutsCheatSheet: (props: CheatSheetProps) => {
    builtinCommandMocks.cheatSheets.push(props)
    return null
  },
}))

vi.mock('@s4wave/web/command/focus-context.js', () => ({
  useFocusContextResolver: () => () => [],
}))

vi.mock('@s4wave/web/ui/toast.js', () => ({
  toast: {
    error: vi.fn(),
    success: vi.fn(),
  },
}))

vi.mock('@s4wave/app/AboutDialog.js', () => ({
  AboutDialog: () => null,
}))

vi.mock('@s4wave/app/EmailSupportDialog.js', () => ({
  EmailSupportDialog: () => null,
}))

vi.mock('@s4wave/app/github.js', () => ({
  DISCORD_INVITE_URL: 'https://discord.example',
  GITHUB_ISSUES_URL: 'https://issues.example',
}))

vi.mock('@s4wave/app/urls.js', () => ({
  SPACEWAVE_PUBLIC_BASE_URL: 'https://spacewave.example',
}))

vi.mock('@s4wave/app/hooks/useAddSpaceRootAlias.js', () => ({
  useAddSpaceRootAlias: () => ({
    add: builtinCommandMocks.addRootAlias,
    canAdd: true,
  }),
}))

vi.mock('@s4wave/app/session/SelectAccountCommand.js', () => ({
  SelectAccountCommand: () => null,
}))
vi.mock('@s4wave/app/shell-tab-context.js', () => ({
  useShellTabs: () => ({
    tabs: builtinCommandMocks.tabs,
    activeTabId: 'home',
    openPathInActiveTabset: builtinCommandMocks.openPathInActiveTabset,
    closeShellTab: builtinCommandMocks.closeShellTab,
    resetShellTabs: builtinCommandMocks.resetShellTabs,
  }),
}))

vi.mock('@s4wave/web/router/app-path.js', async (importOriginal) => ({
  ...(await importOriginal()),
  getAppPath: () => builtinCommandMocks.appPath,
  setAppPath: (path: string) => builtinCommandMocks.setAppPath(path),
}))

function findCommand(commandId: string): RegisteredCommand | undefined {
  return builtinCommandMocks.commands.find((cmd) => cmd.commandId === commandId)
}

describe('BuiltinCommands', () => {
  beforeEach(() => {
    builtinCommandMocks = {
      isDesktop: true,
      commands: [],
      quitDesktopRuntime: vi.fn(() => Promise.resolve()),
      addRootAlias: vi.fn(),
      resetShellTabs: vi.fn(),
      openPathInActiveTabset: vi.fn(),
      closeShellTab: vi.fn(),
      appPath: '/',
      setAppPath: vi.fn(),
      tabs: [{ id: 'home', path: '/' }],
      cheatSheets: [],
    }
  })

  afterEach(() => {
    cleanup()
    vi.clearAllMocks()
  })

  it('registers Close Window and Quit only for desktop mode', () => {
    render(<BuiltinCommands />)

    expect(findCommand('spacewave.file.close-window')).toMatchObject({
      label: 'Close Window',
    })
    expect(findCommand('spacewave.file.close-window')).not.toHaveProperty(
      'menuPath',
    )
    expect(findCommand('spacewave.file.quit')).toMatchObject({
      label: 'Quit',
    })
    expect(findCommand('spacewave.file.quit')).not.toHaveProperty('menuPath')
  })

  it('omits desktop commands outside desktop mode', () => {
    builtinCommandMocks.isDesktop = false

    render(<BuiltinCommands />)

    expect(findCommand('spacewave.file.close-window')).toBeUndefined()
    expect(findCommand('spacewave.file.quit')).toBeUndefined()
  })

  it('deactivates Add State Root outside desktop mode', () => {
    builtinCommandMocks.isDesktop = false

    render(<BuiltinCommands />)

    expect(findCommand('spacewave.root.add')).toMatchObject({
      active: false,
    })
    expect(findCommand('spacewave.root.add')).not.toHaveProperty('menuPath')
  })

  it('routes File Quit through the desktop runtime quit bridge', async () => {
    render(<BuiltinCommands />)

    findCommand('spacewave.file.quit')?.handler({})

    await waitFor(() => {
      expect(builtinCommandMocks.quitDesktopRuntime).toHaveBeenCalledTimes(1)
    })
  })

  it('opens Documentation through provider Shell Tab semantics inside a session', () => {
    builtinCommandMocks.appPath = '/u/1'
    render(<BuiltinCommands />)

    findCommand('spacewave.help.docs')?.handler({})

    expect(builtinCommandMocks.openPathInActiveTabset).toHaveBeenCalledWith(
      '/docs',
      { afterTabId: 'home', focusExisting: true },
    )
    expect(builtinCommandMocks.setAppPath).not.toHaveBeenCalled()
  })

  it('opens Documentation through provider Shell Tab semantics from home', () => {
    builtinCommandMocks.appPath = '/'
    render(<BuiltinCommands />)

    findCommand('spacewave.help.docs')?.handler({})

    expect(builtinCommandMocks.openPathInActiveTabset).toHaveBeenCalledWith(
      '/docs',
      { afterTabId: 'home', focusExisting: true },
    )
    expect(builtinCommandMocks.setAppPath).not.toHaveBeenCalled()
  })
  it('opens a new tab on the page of the session the person is in', () => {
    builtinCommandMocks.tabs = [{ id: 'home', path: '/u/3/so/space/-/files' }]
    render(<BuiltinCommands />)

    const command = findCommand('spacewave.shell.new-tab')
    expect(command).toMatchObject({ menuPath: 'File/New Tab' })
    command?.handler({})

    expect(builtinCommandMocks.openPathInActiveTabset).toHaveBeenCalledWith(
      '/u/3',
      { afterTabId: 'home' },
    )
  })

  it('closes the active tab and never the last one', () => {
    const view = render(<BuiltinCommands />)
    expect(findCommand('spacewave.shell.close-tab')).toMatchObject({
      menuPath: 'File/Close Tab',
      enabled: false,
    })
    view.unmount()

    builtinCommandMocks.commands = []
    builtinCommandMocks.tabs = [
      { id: 'home', path: '/' },
      { id: 'docs', path: '/docs' },
    ]
    render(<BuiltinCommands />)
    findCommand('spacewave.shell.close-tab')?.handler({})

    expect(builtinCommandMocks.closeShellTab).toHaveBeenCalledWith('home')
  })

  it('exposes a visible Shell reset command through the menu owner', () => {
    render(<BuiltinCommands />)

    const command = findCommand('spacewave.shell.reset-tabs')
    expect(command).toMatchObject({
      label: 'Reset Shell Tabs',
      menuPath: 'View/Reset Shell Tabs',
    })

    command?.handler({})
    expect(builtinCommandMocks.resetShellTabs).toHaveBeenCalledTimes(1)
  })

  it('opens the shortcuts tab of the session the person is working in', () => {
    builtinCommandMocks.tabs = [{ id: 'home', path: '/u/3/so/abc' }]
    render(<BuiltinCommands />)

    expect(
      findCommand('spacewave.preferences.keyboard-shortcuts'),
    ).toMatchObject({
      label: 'Customize Keyboard Shortcuts',
      menuPath: 'Tools/Keyboard Shortcuts',
      menuGroup: 10,
      menuOrder: 1,
    })

    act(() => {
      findCommand('spacewave.preferences.keyboard-shortcuts')?.handler({})
    })

    expect(builtinCommandMocks.openPathInActiveTabset).toHaveBeenCalledWith(
      '/u/3/settings/shortcuts',
      { afterTabId: 'home', focusExisting: true },
    )
  })

  it('opens the shortcuts tab outside a session', () => {
    render(<BuiltinCommands />)

    act(() => {
      findCommand('spacewave.preferences.keyboard-shortcuts')?.handler({})
    })

    expect(builtinCommandMocks.openPathInActiveTabset).toHaveBeenCalledWith(
      '/shortcuts',
      { afterTabId: 'home', focusExisting: true },
    )
  })

  it('shows the shortcut list from the help command and leaves it for the tab', () => {
    render(<BuiltinCommands />)
    expect(builtinCommandMocks.cheatSheets.at(-1)?.open).toBe(false)

    act(() => {
      findCommand('spacewave.help.shortcuts')?.handler({})
    })
    expect(builtinCommandMocks.cheatSheets.at(-1)?.open).toBe(true)

    act(() => {
      builtinCommandMocks.cheatSheets.at(-1)?.onCustomize()
    })
    expect(builtinCommandMocks.cheatSheets.at(-1)?.open).toBe(false)
    expect(builtinCommandMocks.openPathInActiveTabset).toHaveBeenCalledWith(
      '/shortcuts',
      { afterTabId: 'home', focusExisting: true },
    )
  })
})
