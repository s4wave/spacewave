import { createContext, use, useEffect, useId } from 'react'

export const brandTitle = 'Spacewave'

const routeTitles: Record<string, string> = {
  auth: 'Account',
  checkout: 'Checkout',
  community: 'Community',
  debug: 'Debug',
  display: 'Display',
  dmca: 'DMCA',
  download: 'Download',
  join: 'Join Space',
  licenses: 'Licenses',
  login: 'Login',
  pair: 'Pair Device',
  pricing: 'Pricing',
  privacy: 'Privacy',
  quickstart: 'Quickstart',
  recover: 'Recover Account',
  sessions: 'Sessions',
  signup: 'Sign Up',
  tos: 'Terms of Service',
}

export interface DocumentTitleParts {
  view?: string
  space?: string
}

export interface UseDocumentTitleOptions {
  active?: boolean
  priority?: number
}

export interface DocumentTitleCandidate {
  priority: number
  title: string
}

export interface DocumentTitleContextValue {
  update: (id: string, candidate: DocumentTitleCandidate | null) => void
}

// DocumentTitleContext carries the title update callback from DocumentTitleProvider.
export const DocumentTitleContext =
  createContext<DocumentTitleContextValue | null>(null)

function humanizeRouteSegment(segment: string): string {
  let decoded = segment
  try {
    decoded = decodeURIComponent(segment)
  } catch {
    // Keep malformed external URL text usable as a title fallback.
  }
  return decoded
    .replace(/[-_]+/g, ' ')
    .replace(/\b\w/g, (character) => character.toUpperCase())
}

// buildDocumentTitle formats the most-specific available context first.
export function buildDocumentTitle(parts: DocumentTitleParts): string {
  const seen = new Set<string>()
  const titleParts = [parts.view, parts.space, brandTitle].flatMap((part) => {
    const value = part?.trim() ?? ''
    const key = value.toLocaleLowerCase()
    if (!value || seen.has(key)) return []
    seen.add(key)
    return [value]
  })
  return titleParts.join(' - ')
}

// getSpaceDocumentTitleName returns a stable label for unnamed Spaces.
export function getSpaceDocumentTitleName(
  name: string,
  spaceId: string,
): string {
  const value = name.trim()
  return value && value !== spaceId ? value : 'Space'
}

// getRouteDocumentTitleParts derives the live fallback before resources load.
export function getRouteDocumentTitleParts(
  path: string,
  fallbackName: string,
): DocumentTitleParts {
  const segments = path.split('/').filter(Boolean)
  const fallback = fallbackName.trim()
  if (segments.length === 0) {
    return fallback && fallback !== 'Home' && fallback !== 'Tab'
      ? { view: fallback }
      : {}
  }
  if (path === '/landing') return {}

  if (fallback && fallback !== 'Home' && fallback !== 'Tab') {
    return { view: fallback }
  }

  const [section, detail] = segments
  if (section === 'landing') {
    return detail ? { view: humanizeRouteSegment(detail) } : {}
  }
  const sectionTitle = routeTitles[section]
  if (sectionTitle) return { view: sectionTitle }

  const lastSegment = segments.at(-1)
  return lastSegment ? { view: humanizeRouteSegment(lastSegment) } : {}
}

// useDocumentTitle publishes title parts to DocumentTitleProvider.
export function useDocumentTitle(
  parts: DocumentTitleParts,
  options: UseDocumentTitleOptions = {},
): void {
  const context = use(DocumentTitleContext)
  const id = useId()
  const active = options.active ?? true
  const priority = options.priority ?? 0
  const title = buildDocumentTitle(parts)

  useEffect(() => {
    if (!context || !active) return
    context.update(id, { priority, title })
    return () => context.update(id, null)
  }, [active, context, id, priority, title])
}
