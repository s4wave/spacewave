import { useCallback, useState } from 'react'
import { isDesktop, quitDesktopRuntime } from '@aptre/bldr'

import { useAppNavigation } from '@s4wave/web/sdk/app/environment.js'
import { useCommand } from '@s4wave/web/command/useCommand.js'
import { useFocusContextResolver } from '@s4wave/web/command/focus-context.js'
import { ShortcutsCheatSheet } from '@s4wave/web/command/ShortcutsCheatSheet.js'
import {
  CommandFocusContext,
  CommandSurface,
} from '@s4wave/sdk/command/command.pb.js'
import { toast } from '@s4wave/web/ui/toast.js'
import { AboutDialog } from '@s4wave/app/AboutDialog.js'
import { EmailSupportDialog } from '@s4wave/app/EmailSupportDialog.js'
import { DISCORD_INVITE_URL, GITHUB_ISSUES_URL } from '@s4wave/app/github.js'
import { SPACEWAVE_PUBLIC_BASE_URL } from '@s4wave/app/urls.js'
import { useAddSpaceRootAlias } from '@s4wave/app/hooks/useAddSpaceRootAlias.js'
import { useShellTabs } from '@s4wave/app/shell-tab-context.js'
import { buildContextualShellTab } from '@s4wave/app/shell-layout-tab-utils.js'
import { SelectAccountCommand } from '@s4wave/app/session/SelectAccountCommand.js'

const noFocusContexts: readonly CommandFocusContext[] = []

// BuiltinCommands registers built-in commands with the command registry.
// BuiltinCommands returns null (no UI).
export function BuiltinCommands() {
  const { getAppPath, setAppPath } = useAppNavigation()
  const {
    tabs,
    activeTabId,
    openPathInActiveTabset,
    closeShellTab,
    resetShellTabs,
  } = useShellTabs()
  const resolveFocusContexts = useFocusContextResolver()
  // cheatSheet holds where the person was working when they asked for the
  // shortcut list, or null while it is closed.
  const [cheatSheet, setCheatSheet] = useState<
    readonly CommandFocusContext[] | null
  >(null)
  const [aboutOpen, setAboutOpen] = useState(false)
  const [emailSupportOpen, setEmailSupportOpen] = useState(false)
  const { add: addRootAlias, canAdd: canAddRootAlias } = useAddSpaceRootAlias()

  // handleOpenPathInTabset opens a path as a shell tab of whichever tabset the
  // user is working in. A menu command must not write the path to the route
  // itself: in a split that route is the layout, so replacing it collapses the
  // split the command was invoked from and takes the tab strip with it.
  const handleOpenPathInTabset = useCallback(
    (path: string) => {
      openPathInActiveTabset(path, {
        afterTabId: activeTabId || undefined,
        focusExisting: true,
      })
    },
    [activeTabId, openPathInActiveTabset],
  )

  // openShortcutsTab opens the keyboard shortcuts tab. Inside a session the
  // tab lives under that session's path, so it edits that account's keymap.
  const openShortcutsTab = useCallback(() => {
    const activePath = tabs.find((tab) => tab.id === activeTabId)?.path ?? ''
    const session = /^\/u\/(\d+)(?:\/|$)/.exec(activePath)
    setCheatSheet(null)
    handleOpenPathInTabset(
      session ? `/u/${session[1]}/settings/shortcuts` : '/shortcuts',
    )
  }, [tabs, activeTabId, handleOpenPathInTabset])

  useCommand({
    commandId: 'spacewave.shell.new-tab',
    label: 'New Tab',
    menuPath: 'File/New Tab',
    menuGroup: 5,
    menuOrder: 1,
    handler: useCallback(() => {
      const activePath = tabs.find((tab) => tab.id === activeTabId)?.path
      openPathInActiveTabset(buildContextualShellTab(activePath).path, {
        afterTabId: activeTabId || undefined,
      })
    }, [tabs, activeTabId, openPathInActiveTabset]),
  })

  useCommand({
    commandId: 'spacewave.shell.close-tab',
    label: 'Close Tab',
    menuPath: 'File/Close Tab',
    menuGroup: 5,
    menuOrder: 2,
    enabled: tabs.length > 1,
    handler: useCallback(() => {
      if (tabs.length > 1) closeShellTab(activeTabId)
    }, [tabs.length, activeTabId, closeShellTab]),
  })

  useCommand({
    commandId: 'spacewave.root.add',
    label: 'Add State Root',
    description: 'Register an existing .spacewave state directory',
    active: isDesktop,
    enabled: canAddRootAlias,
    handler: useCallback(() => {
      void addRootAlias()
    }, [addRootAlias]),
  })

  useCommand({
    commandId: 'spacewave.shell.reset-tabs',
    label: 'Reset Shell Tabs',
    description: 'Replace the shared Shell Tab inventory with a fresh Home tab',
    menuPath: 'View/Reset Shell Tabs',
    menuGroup: 20,
    menuOrder: 4,
    handler: useCallback(() => resetShellTabs(), [resetShellTabs]),
  })

  useCommand({
    commandId: 'spacewave.view.fullscreen',
    label: 'Toggle Fullscreen',
    defaultBindings: [
      {
        id: 'default',
        binding: { case: 'combo', value: { combo: 'F11' } },
        surface: CommandSurface.WEB,
      },
    ],
    menuPath: 'View/Fullscreen',
    menuGroup: 20,
    menuOrder: 3,
    handler: useCallback(() => {
      if (document.fullscreenElement) {
        void document.exitFullscreen()
      } else {
        void document.documentElement.requestFullscreen()
      }
    }, []),
  })

  useCommand({
    commandId: 'spacewave.view.copy-link',
    label: 'Copy Link to Current View',
    description: 'Copy a public spacewave.app URL for the current view',
    menuPath: 'View/Copy Link',
    menuGroup: 10,
    menuOrder: 1,
    handler: useCallback(() => {
      const path = getAppPath()
      const url = `${SPACEWAVE_PUBLIC_BASE_URL}/#${path}`
      navigator.clipboard.writeText(url).then(
        () => {
          toast.success('Copied link', {
            description: url,
            duration: 2000,
          })
        },
        () => {
          toast.error('Copy failed', {
            description: 'Could not copy link to clipboard.',
          })
        },
      )
    }, [getAppPath]),
  })

  useCommand({
    commandId: 'spacewave.help.shortcuts',
    label: 'Show Keyboard Shortcuts',
    description: 'List the shortcuts that work where you are',
    menuPath: 'Help/Keyboard Shortcuts',
    menuGroup: 10,
    menuOrder: 2,
    defaultBindings: [
      {
        id: 'default',
        binding: { case: 'combo', value: { combo: '?' } },
        surface: CommandSurface.WEB,
      },
    ],
    handler: useCallback(
      () => setCheatSheet(resolveFocusContexts(document.activeElement)),
      [resolveFocusContexts],
    ),
  })

  useCommand({
    commandId: 'spacewave.preferences.keyboard-shortcuts',
    label: 'Customize Keyboard Shortcuts',
    description: 'See and change the keys that run each command',
    menuPath: 'Tools/Keyboard Shortcuts',
    menuGroup: 10,
    menuOrder: 1,
    handler: openShortcutsTab,
  })

  useCommand({
    commandId: 'spacewave.help.about',
    label: 'About Spacewave',
    menuPath: 'Help/About',
    menuGroup: 90,
    menuOrder: 1,
    handler: useCallback(() => setAboutOpen(true), []),
  })

  useCommand({
    commandId: 'spacewave.help.docs',
    label: 'Documentation',
    menuPath: 'Help/Documentation',
    menuGroup: 10,
    menuOrder: 1,
    handler: useCallback(() => {
      handleOpenPathInTabset('/docs')
    }, [handleOpenPathInTabset]),
  })

  useCommand({
    commandId: 'spacewave.help.changelog',
    label: 'Changelog',
    menuPath: 'Help/Changelog',
    menuGroup: 10,
    menuOrder: 3,
    handler: useCallback(() => {
      setAppPath('/changelog')
    }, [setAppPath]),
  })

  useCommand({
    commandId: 'spacewave.help.report-issue',
    label: 'Report Issue',
    menuPath: 'Help/Report Issue',
    menuGroup: 10,
    menuOrder: 4,
    handler: useCallback(() => {
      window.open(GITHUB_ISSUES_URL, '_blank', 'noopener,noreferrer')
    }, []),
  })

  useCommand({
    commandId: 'spacewave.help.email-support',
    label: 'Email Support',
    menuPath: 'Help/Email Support',
    menuGroup: 10,
    menuOrder: 5,
    handler: useCallback(() => setEmailSupportOpen(true), []),
  })

  useCommand({
    commandId: 'spacewave.help.discord',
    label: 'Discord',
    menuPath: 'Help/Discord',
    menuGroup: 10,
    menuOrder: 6,
    handler: useCallback(() => {
      window.open(DISCORD_INVITE_URL, '_blank', 'noopener,noreferrer')
    }, []),
  })

  return (
    <>
      <SelectAccountCommand />
      {isDesktop && <DesktopBuiltinCommands />}
      <ShortcutsCheatSheet
        open={cheatSheet !== null}
        onOpenChange={(open) => {
          if (!open) setCheatSheet(null)
        }}
        focusContexts={cheatSheet ?? noFocusContexts}
        onCustomize={openShortcutsTab}
      />
      <AboutDialog open={aboutOpen} onOpenChange={setAboutOpen} />
      <EmailSupportDialog
        open={emailSupportOpen}
        onOpenChange={setEmailSupportOpen}
      />
    </>
  )
}

function DesktopBuiltinCommands() {
  useCommand({
    commandId: 'spacewave.file.close-window',
    label: 'Close Window',
    defaultBindings: [
      {
        id: 'default',
        binding: { case: 'combo', value: { combo: 'CmdOrCtrl+W' } },
        surface: CommandSurface.WEB,
      },
    ],
    handler: useCallback(() => {
      window.close()
    }, []),
  })

  useCommand({
    commandId: 'spacewave.file.quit',
    label: 'Quit',
    defaultBindings: [
      {
        id: 'default',
        binding: { case: 'combo', value: { combo: 'CmdOrCtrl+Q' } },
        surface: CommandSurface.WEB,
      },
    ],
    handler: useCallback(() => {
      quitDesktopRuntime().catch((err: unknown) => {
        console.error('Quit desktop runtime failed:', err)
        toast.error('Quit failed', {
          description: 'Could not request desktop shutdown.',
        })
      })
    }, []),
  })

  return null
}
