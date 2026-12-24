import { parse as parseYaml } from 'yaml'

import {
  useResource,
  type Resource,
} from '@aptre/bldr-sdk/hooks/useResource.js'
import type { FSHandle } from '@s4wave/sdk/unixfs/handle.js'

import { safeHref } from '@s4wave/web/ui/safe-href.js'

import { readFileText } from '../read-file.js'

// AuthorInfo represents a single author's display data.
export interface AuthorInfo {
  // name is the display name of the author.
  name: string
  // avatar is a URL to the author's avatar image.
  avatar?: string
  // url is a link to the author's profile.
  url?: string
  // bio is a short biography.
  bio?: string
}

// AuthorRegistry maps author slugs to their display data.
export type AuthorRegistry = Record<string, AuthorInfo>

// textField returns a YAML value when it is text. YAML can produce a value of
// any type for a field that any writer of the Space can edit.
function textField(value: unknown): string | undefined {
  return typeof value === 'string' && value ? value : undefined
}

// parseAuthorRegistry parses YAML content into an AuthorRegistry. It omits a
// field that is not text, and an avatar whose URL safeHref does not allow.
export function parseAuthorRegistry(yamlContent: string): AuthorRegistry {
  const parsed: unknown = parseYaml(yamlContent)
  if (!parsed || typeof parsed !== 'object') return {}

  const registry: AuthorRegistry = {}
  for (const [slug, value] of Object.entries(
    parsed as Record<string, unknown>,
  )) {
    if (!value || typeof value !== 'object') continue
    const entry = value as Record<string, unknown>
    const avatar = safeHref(entry.avatar)
    registry[slug] = {
      name: textField(entry.name) ?? slug,
      avatar: avatar === '#' ? undefined : avatar,
      url: textField(entry.url),
      bio: textField(entry.bio),
    }
  }
  return registry
}

// useAuthorRegistry reads and parses an authors.yaml file from UnixFS.
// useAuthorRegistry falls back to an empty registry if the file is missing or
// unparseable.
export function useAuthorRegistry(
  rootHandle: Resource<FSHandle>,
  registryPath: string,
): Resource<AuthorRegistry> {
  const path = registryPath || 'authors.yaml'

  return useResource(
    rootHandle,
    async (root, signal) => {
      if (!root) return {}
      try {
        const child = await root.lookup(path, signal)
        const text = await readFileText(child, signal).finally(() =>
          child.release(),
        )
        return parseAuthorRegistry(text)
      } catch {
        // Return an empty registry if the file is not found or unreadable.
        return {}
      }
    },
    [path],
  )
}

// resolveAuthor looks up an author slug in the registry.
// resolveAuthor returns the AuthorInfo if found, or a fallback with the raw
// slug as the name.
export function resolveAuthor(
  registry: AuthorRegistry,
  slug: string | undefined,
): AuthorInfo | null {
  if (!slug) return null
  return registry[slug] ?? { name: slug }
}
