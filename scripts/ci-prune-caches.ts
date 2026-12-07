// ci-prune-caches deletes the GitHub Actions cache entries that no job will
// restore again, so the repository stays under its 10 GB cache quota and LRU
// eviction never reaches an entry a scheduled job still needs.
//
// Many cache keys end in a value that changes every run or revision: a run
// ID, a commit, or a hash of go.sum. A job restores the newest entry of such a
// family through its restore-keys prefix, or one exact key, so once a newer
// entry of the family exists on the same ref, an older entry that no job has
// restored since then is dead weight. An entry whose branch is deleted or
// whose pull request is closed can never be restored either, because a cache is
// visible only to its own ref and the refs below it.
//
// It reads the cache list and the live refs through the gh CLI, so it runs
// with the workflow's GH_TOKEN or a developer's gh login. Run it from the
// repository root: bun scripts/ci-prune-caches.ts [--dry-run]

import { execFileSync } from 'node:child_process'

// supersededGraceMs is how long a newer entry must exist before it supersedes
// its older siblings. Two jobs whose keys share a family but hash different
// inputs each keep a current entry; the grace lets the next run of the other
// job restore its own entry, which marks it in use, before it can be pruned.
export const supersededGraceMs = 60 * 60 * 1000

// CacheEntry is one Actions cache entry as the REST API lists it.
export interface CacheEntry {
  id: number
  ref: string
  key: string
  createdAt: Date
  lastAccessedAt: Date
  sizeInBytes: number
}

// cacheFamily strips the per-run part of a cache key: a trailing segment that
// is a run ID or a hexadecimal commit or content hash. A key with no such
// segment, such as a pinned tool version, is its own family.
export function cacheFamily(key: string): string {
  const cut = key.lastIndexOf('-')
  if (cut < 0) {
    return key
  }
  const tail = key.slice(cut + 1)
  return /^(\d+|[0-9a-f]{7,})$/.test(tail) ? key.slice(0, cut) : key
}

// selectStale returns the entries to delete: those on a ref that no longer
// exists, and those superseded by a newer entry of their family on the same
// ref that no job has restored since that entry was saved.
export function selectStale(
  entries: readonly CacheEntry[],
  isLiveRef: (ref: string) => boolean,
  now: Date,
): CacheEntry[] {
  const stale: CacheEntry[] = []
  const newest = new Map<string, CacheEntry>()

  // Drop entries of dead refs and find each live family's newest entry.
  for (const entry of entries) {
    if (!isLiveRef(entry.ref)) {
      stale.push(entry)
      continue
    }
    const group = entry.ref + '\n' + cacheFamily(entry.key)
    const held = newest.get(group)
    if (!held || entry.createdAt > held.createdAt) {
      newest.set(group, entry)
    }
  }

  // Drop older siblings unused since a newer entry passed its grace period.
  for (const entry of entries) {
    if (!isLiveRef(entry.ref)) {
      continue
    }
    const head = newest.get(entry.ref + '\n' + cacheFamily(entry.key))
    if (
      head &&
      head !== entry &&
      now.getTime() - head.createdAt.getTime() >= supersededGraceMs &&
      entry.lastAccessedAt < head.createdAt
    ) {
      stale.push(entry)
    }
  }
  return stale
}

// gh runs one gh CLI command and returns its standard output.
function gh(args: string[]): string {
  return execFileSync('gh', args, {
    encoding: 'utf8',
    maxBuffer: 64 << 20,
  })
}

// listCaches reads every cache entry of the repository.
function listCaches(repo: string): CacheEntry[] {
  const out = gh([
    'api',
    '--paginate',
    `repos/${repo}/actions/caches?per_page=100`,
    '--jq',
    '.actions_caches[]',
  ])
  return out
    .split('\n')
    .filter((line) => line !== '')
    .map((line) => {
      const raw = JSON.parse(line) as {
        id: number
        ref: string
        key: string
        created_at: string
        last_accessed_at: string
        size_in_bytes: number
      }
      return {
        id: raw.id,
        ref: raw.ref,
        key: raw.key,
        createdAt: new Date(raw.created_at),
        lastAccessedAt: new Date(raw.last_accessed_at),
        sizeInBytes: raw.size_in_bytes,
      }
    })
}

// liveRefChecker answers whether a cache's ref still exists: a branch that is
// listed, or a pull request that is open. Other refs, such as tags, count as
// live. Each pull request is looked up once.
function liveRefChecker(repo: string): (ref: string) => boolean {
  const branches = new Set(
    gh([
      'api',
      '--paginate',
      `repos/${repo}/branches?per_page=100`,
      '--jq',
      '.[].name',
    ])
      .split('\n')
      .filter((name) => name !== ''),
  )
  const pulls = new Map<string, boolean>()
  return (ref) => {
    if (ref.startsWith('refs/heads/')) {
      return branches.has(ref.slice('refs/heads/'.length))
    }
    const pull = /^refs\/pull\/(\d+)\//.exec(ref)
    if (!pull) {
      return true
    }
    let open = pulls.get(pull[1])
    if (open === undefined) {
      open =
        gh([
          'api',
          `repos/${repo}/pulls/${pull[1]}`,
          '--jq',
          '.state',
        ]).trim() === 'open'
      pulls.set(pull[1], open)
    }
    return open
  }
}

if (import.meta.main) {
  // Select the stale entries of the current repository.
  const dryRun = process.argv.includes('--dry-run')
  const repo =
    process.env.GITHUB_REPOSITORY ??
    gh([
      'repo',
      'view',
      '--json',
      'nameWithOwner',
      '--jq',
      '.nameWithOwner',
    ]).trim()
  const entries = listCaches(repo)
  const stale = selectStale(entries, liveRefChecker(repo), new Date())

  // Delete them, reporting each entry and the bytes before and after.
  const total = (list: readonly CacheEntry[]) =>
    list.reduce((sum, entry) => sum + entry.sizeInBytes, 0)
  for (const entry of stale) {
    console.log(
      `${dryRun ? 'would delete' : 'delete'} ${entry.sizeInBytes} ${entry.ref} ${entry.key}`,
    )
    if (!dryRun) {
      gh(['api', '-X', 'DELETE', `repos/${repo}/actions/caches/${entry.id}`])
    }
  }
  console.log(
    `caches: ${entries.length} entries, ${total(entries)} bytes; stale: ${stale.length} entries, ${total(stale)} bytes`,
  )
}
