import { useCallback } from 'react'
import { useWatchStateRpc } from '@aptre/bldr-react'
import { useResourceValue } from '@aptre/bldr-sdk/hooks/useResource.js'

import {
  SessionContext,
  useSessionIndex,
  useSessionNavigate,
} from '@s4wave/web/contexts/resource-contexts.js'
import { useIsTabActive } from '@s4wave/web/contexts/tab-active-context.js'
import { useCommand } from '@s4wave/web/command/useCommand.js'
import type { SubItemsCallback } from '@s4wave/web/command/CommandContext.js'
import { useNavigate } from '@s4wave/web/router/router-context.js'
import { useBottomBarSetOpenMenu } from '@s4wave/web/frame/bottom-bar-context.js'
import { useShellTabs } from '@s4wave/app/shell-tab-context.js'
import { useHasCliTerminal } from '@s4wave/app/terminal/use-has-cli-terminal.js'
import {
  WatchResourcesListRequest,
  WatchResourcesListResponse,
} from '@s4wave/sdk/session/session.pb.js'

// SessionCommands registers session-scoped commands that need access
// to the Session context (space list, etc). SessionCommands returns null
// (no UI).
export function SessionCommands() {
  const sessionResource = SessionContext.useContext()
  const session = useResourceValue(sessionResource)
  const navigateSession = useSessionNavigate()
  const navigate = useNavigate()
  const setOpenMenu = useBottomBarSetOpenMenu()
  const isTabActive = useIsTabActive()
  const sessionIdx = useSessionIndex()
  const { activeTabId, openPathInActiveTabset } = useShellTabs()

  const resourcesList = useWatchStateRpc(
    useCallback(
      (req: WatchResourcesListRequest, signal: AbortSignal) =>
        session?.watchResourcesList(req, signal) ?? null,
      [session],
    ),
    {},
    WatchResourcesListRequest.equals,
    WatchResourcesListResponse.equals,
  )

  const subItems: SubItemsCallback = useCallback(
    (query: string) => {
      const spaces = resourcesList?.spacesList ?? []
      const q = query.toLowerCase()
      return Promise.resolve(
        spaces.flatMap((entry) => {
          const id = entry.entry?.ref?.providerResourceRef?.id
          if (!id) return []
          const label = entry.spaceMeta?.name ?? 'Untitled'
          if (q && !label.toLowerCase().includes(q)) return []
          return [
            {
              id,
              label,
            },
          ]
        }),
      )
    },
    [resourcesList],
  )

  useCommand({
    commandId: 'spacewave.session.lock',
    label: 'Lock Session',
    description: 'Lock the current session and return to session list',
    active: isTabActive,
    handler: useCallback(() => {
      navigate({ path: '/sessions' })
    }, [navigate]),
  })

  useCommand({
    commandId: 'spacewave.session.settings',
    label: 'Account Settings',
    description: 'Rename, lock, transfer or delete this account',
    active: isTabActive,
    handler: useCallback(() => {
      setOpenMenu?.('account')
    }, [setOpenMenu]),
  })

  useCommand({
    commandId: 'spacewave.session.join-space',
    label: 'Join Space',
    description: 'Join a shared space via invite code or link',
    menuPath: 'File/Join Space',
    menuGroup: 20,
    menuOrder: 2,
    active: isTabActive,
    handler: useCallback(() => {
      navigateSession({ path: 'join' })
    }, [navigateSession]),
  })

  useCommand({
    commandId: 'spacewave.session.cli-setup',
    label: 'Command Line Setup',
    description: "Run spacewave commands in your computer's terminal",
    active: isTabActive,
    handler: useCallback(() => {
      navigateSession({ path: 'settings/cli' })
    }, [navigateSession]),
  })

  const hasTerminal = useHasCliTerminal()
  useCommand({
    commandId: 'spacewave.session.open-cli-terminal',
    label: 'Open CLI terminal',
    description: 'Open the in-app browser CLI terminal',
    active: isTabActive && hasTerminal,
    handler: useCallback(() => {
      const terminalPath =
        sessionIdx != null
          ? `/u/${sessionIdx}/settings/cli/terminal`
          : '/settings/cli/terminal'
      openPathInActiveTabset(terminalPath, {
        afterTabId: activeTabId,
        focusExisting: false,
        select: true,
      })
    }, [activeTabId, openPathInActiveTabset, sessionIdx]),
  })

  useCommand({
    commandId: 'spacewave.nav.home',
    label: 'Go Home',
    description: 'Navigate to the session dashboard',
    menuPath: 'View/Go Home',
    menuGroup: 30,
    menuOrder: 4,
    active: isTabActive,
    handler: useCallback(() => {
      navigateSession({ path: '' })
    }, [navigateSession]),
  })

  useCommand({
    commandId: 'spacewave.nav.chat-rooms',
    label: 'Go to Rooms',
    description: 'List the chat rooms of every space, unread first',
    menuPath: 'View/Go to Rooms',
    menuGroup: 30,
    menuOrder: 6,
    active: isTabActive,
    handler: useCallback(() => {
      navigateSession({ path: 'chat' })
    }, [navigateSession]),
  })

  useCommand({
    commandId: 'spacewave.nav.go-to-space',
    label: 'Go to Space',
    description: 'Navigate to a space in the current session',
    menuPath: 'View/Go to Space',
    menuGroup: 30,
    menuOrder: 5,
    active: isTabActive,
    hasSubItems: true,
    subItems,
    handler: useCallback(
      (args: Record<string, string>) => {
        const spaceId = args.subItemId
        if (spaceId) {
          navigateSession({ path: `so/${spaceId}` })
          return
        }
        navigateSession({ path: '' })
      },
      [navigateSession],
    ),
  })
  return null
}
