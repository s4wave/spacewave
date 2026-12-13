// SYSTEM_SOURCE_PREFIXES lists internal UnixFS namespaces that hold caches,
// artifacts, or build outputs rather than authored plugin source folders.
const SYSTEM_SOURCE_PREFIXES = [
  'glados/',
  'git-lfs/',
  'llm-attachment/',
  'bldr/',
  'forge/',
  'builds/',
] as const

/** isSystemSourceFolder reports whether a UnixFS key belongs to an internal namespace. */
export function isSystemSourceFolder(key: string): boolean {
  const trimmed = key.trim()
  if (trimmed === '') return true
  for (const prefix of SYSTEM_SOURCE_PREFIXES) {
    if (trimmed === prefix.slice(0, -1) || trimmed.startsWith(prefix)) {
      return true
    }
  }
  const segments = trimmed.split('/')
  return segments.some((segment) => segment.startsWith('.'))
}

function compareSourceKeys(a: string, b: string): number {
  const depthDiff = a.split('/').length - b.split('/').length
  if (depthDiff !== 0) return depthDiff
  return a.localeCompare(b, undefined, { sensitivity: 'base' })
}

export interface PartitionedPluginSources {
  /** User-authored candidate folders, sorted shallowest-first then alphabetically. */
  folders: string[]
  /** Internal/system UnixFS folders hidden by default. */
  systemFolders: string[]
}

/**
 * partitionPluginSources separates user source folders from internal caches and
 * artifacts so the picker starts clean even in Spaces with thousands of system objects.
 */
export function partitionPluginSources(
  keys: readonly string[],
): PartitionedPluginSources {
  const folders: string[] = []
  const systemFolders: string[] = []
  for (const key of keys) {
    if (isSystemSourceFolder(key)) {
      systemFolders.push(key)
    } else {
      folders.push(key)
    }
  }
  folders.sort(compareSourceKeys)
  systemFolders.sort(compareSourceKeys)
  return { folders, systemFolders }
}

/** filterSourceKeys narrows keys by case-insensitive substring match, capped for DOM speed. */
export function filterSourceKeys(
  keys: readonly string[],
  query: string,
  limit = 100,
): { items: string[]; hiddenCount: number } {
  const needle = query.trim().toLowerCase()
  const matched =
    needle === ''
      ? keys
      : keys.filter((key) => key.toLowerCase().includes(needle))
  if (matched.length <= limit) {
    return { items: [...matched], hiddenCount: 0 }
  }
  return {
    items: matched.slice(0, limit),
    hiddenCount: matched.length - limit,
  }
}
