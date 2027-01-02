import { parseObjectUri } from '@s4wave/sdk/space/object-uri.js'
import {
  deriveObjectTabTitle,
  type ObjectTabTitleInput,
} from '@s4wave/web/space/object-tree.js'

// ShellTab represents a single tab in the editor shell.
export interface ShellTab {
  id: string
  name: string
  path: string
  // customName overrides the auto-derived name when set.
  // Clearing it (setting to empty string or undefined) reverts to the
  // default name.
  customName?: string
}

// getTabDisplayName returns the display name for a tab.
// The function uses customName if set, otherwise falls back to the
// auto-derived name.
export function getTabDisplayName(tab: ShellTab): string {
  if (tab.customName) return tab.customName
  return tab.name
}

// getTabNameFromPath derives a tab name from a URL path and optional object metadata.
export function getTabNameFromPath(
  path: string,
  objectContext?: Omit<ObjectTabTitleInput, 'objectKey'>,
): string {
  const normalized = path.replace(/^\/+/, '')

  if (!normalized || normalized === '/') {
    return 'Home'
  }

  if (normalized === 'community') {
    return 'Community'
  }

  if (normalized === 'login') {
    return 'Login'
  }

  if (normalized.startsWith('quickstart')) {
    return 'Quickstart'
  }

  if (normalized.startsWith('blog')) {
    return 'Blog'
  }

  if (normalized.startsWith('docs')) {
    return 'Docs'
  }

  if (normalized.startsWith('changelog')) {
    return 'Changelog'
  }
  if (normalized === 'pair' || normalized.startsWith('pair/')) {
    return 'Pair device'
  }

  if (normalized === 'setup/link-device') {
    return 'Link device'
  }
  if (normalized === 'shortcuts') {
    return 'Shortcuts'
  }
  if (normalized === 'settings/cli/terminal') {
    return 'Terminal'
  }

  if (normalized.startsWith('u/')) {
    const parts = normalized.split('/')
    if (parts.length >= 4 && parts[2] === 'so') {
      const objectKey = getTabObjectKey(normalized)
      return objectKey
        ? deriveObjectTabTitle({ ...objectContext, objectKey })
        : 'Space'
    }
    if (parts.length >= 3 && parts[2] === 'pair') {
      return 'Pair device'
    }
    if (parts.length >= 4 && parts[2] === 'devices') {
      return 'Devices'
    }
    if (
      parts.length >= 4 &&
      parts[2] === 'setup' &&
      parts[3] === 'link-device'
    ) {
      return 'Link device'
    }
    if (
      parts.length >= 5 &&
      parts[2] === 'settings' &&
      parts[3] === 'cli' &&
      parts[4] === 'terminal'
    ) {
      return 'Terminal'
    }
    if (
      parts.length >= 4 &&
      parts[2] === 'settings' &&
      parts[3] === 'shortcuts'
    ) {
      return 'Shortcuts'
    }
    if (parts.length >= 4 && parts[2] === 'settings') {
      return 'Settings'
    }
    return parts.length === 2 || !parts[2] ? 'Spaces' : 'Session'
  }

  return 'Tab'
}

// getTabObjectKey returns the key of the Space object a tab path shows, from
// /u/{idx}/so/{spaceId}/-/{objectKey}/..., or an empty string when the path
// shows no object.
export function getTabObjectKey(path: string): string {
  const match = /^\/?u\/[^/]+\/so\/[^/]+\/-\/(.+)$/.exec(path)
  return match ? parseObjectUri(match[1]).objectKey : ''
}

// isTabSpacePath reports whether a tab path shows a Space itself, and none of
// its objects.
export function isTabSpacePath(path: string): boolean {
  return /^\/?u\/[^/]+\/so\/[^/]+(\/-)?\/?$/.test(path)
}

// generateTabId generates a unique tab ID.
export function generateTabId(): string {
  return `tab-${Date.now()}-${Math.random().toString(36).slice(2, 9)}`
}

// DEFAULT_HOME_TAB is the default tab shown when no tabs exist.
export const DEFAULT_HOME_TAB: ShellTab = {
  id: 'home',
  name: 'Home',
  path: '/',
}

// getSessionPathFromPath extracts the session base path from a URL path.
// The function returns `/u/{sessionIndex}` if the path is within a session,
// otherwise null.
export function getSessionPathFromPath(path: string): string | null {
  const match = path.match(/^\/u\/(\d+)/)
  if (match) {
    return `/u/${match[1]}`
  }
  return null
}
