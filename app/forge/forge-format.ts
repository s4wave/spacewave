import { useMemo } from 'react'

import { SpaceContainerContext } from '@s4wave/web/contexts/space-container-context.js'
import { getObjectDisplayName } from '@s4wave/web/space/object-tree.js'

// formatAge words the time from date to now as a short age, such as
// "41m ago", or "in 3m" for a time still ahead.
export function formatAge(date: Date, now: number = Date.now()): string {
  const diff = Math.round((now - date.getTime()) / 1000)
  const s = Math.abs(diff)
  let v: string
  if (s < 60) v = `${s}s`
  else if (s < 5400) v = `${Math.round(s / 60)}m`
  else if (s < 172800) v = `${Math.round(s / 3600)}h`
  else v = `${Math.round(s / 86400)}d`
  if (s < 5) return 'just now'
  return diff >= 0 ? `${v} ago` : `in ${v}`
}

// formatWhen words a date for a fact: the local date and time, then the age.
export function formatWhen(date?: Date): string {
  if (!date || Number.isNaN(date.getTime()) || date.getTime() <= 0) return ''
  const local = date.toLocaleString([], {
    month: 'short',
    day: 'numeric',
    hour: '2-digit',
    minute: '2-digit',
  })
  return `${local}, ${formatAge(date)}`
}

// shortKey is the last segment of an object key, or the key itself.
export function shortKey(key: string): string {
  const parts = key.split('/').filter(Boolean)
  return parts[parts.length - 1] ?? key
}

// shortPeer shortens a peer ID to its last eight characters.
export function shortPeer(peerId?: string): string {
  if (!peerId) return ''
  return peerId.length > 12 ? `…${peerId.slice(-8)}` : peerId
}

// useForgeOpen returns a function that opens an object in the Space, or
// undefined outside a Space, where rows draw their names as plain text.
export function useForgeOpen(): ((objectKey: string) => void) | undefined {
  const container = SpaceContainerContext.useContextSafe()
  return useMemo(
    () =>
      container
        ? (objectKey: string) => container.navigateToObjects([objectKey])
        : undefined,
    [container],
  )
}

// idLike matches a key segment that is an id rather than a name: a UUID,
// ULID or long hash.
const idLike =
  /^(?:[0-9a-f]{8}-[0-9a-f-]{27,}|[0-9a-hjkmnp-tv-z]{20,}|[0-9a-f]{16,})$/i

// forgeKeyName names an object from its key: the last segment, or, when that
// is an id, the segment before it in the singular, such as "Plugin build"
// for "plugin-builds/063ad88d-...". fallback names a key with neither.
export function forgeKeyName(objectKey: string, fallback: string): string {
  const parts = objectKey.split('/').filter(Boolean)
  const last = parts.at(-1)
  if (!last) return fallback
  if (!idLike.test(last)) return getObjectDisplayName(objectKey)
  const parent = parts.at(-2)
  if (!parent || parent === 'forge') return fallback
  const name = getObjectDisplayName(parent.replace(/s$/, ''))
  return name.charAt(0).toUpperCase() + name.slice(1).toLowerCase()
}
