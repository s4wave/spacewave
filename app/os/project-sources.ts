import type { Resource } from '@aptre/bldr-sdk/hooks/useResource.js'
import { useResource } from '@aptre/bldr-sdk/hooks/useResource.js'
import { RepoTypeID } from '@go/github.com/s4wave/spacewave/db/git/block/git_typeid.pb.js'
import { WorktreeTypeID } from '@go/github.com/s4wave/spacewave/db/git/world/git_typeid.pb.js'
import {
  FSHostVolumeTypeID,
  FSNodeTypeID,
  FSObjectTypeID,
} from '@go/github.com/s4wave/spacewave/db/unixfs/block/fstree_typeid.pb.js'
import type { Hash } from '@go/github.com/s4wave/spacewave/net/hash/hash.pb.js'
import type { RefInfo } from '@s4wave/sdk/git/repo.pb.js'
import { GitRepoHandle } from '@s4wave/sdk/git/repo.js'
import { GitWorktreeHandle } from '@s4wave/sdk/git/worktree.js'
import { listObjectsWithType } from '@s4wave/sdk/world/types/types.js'
import type { IWorldState } from '@s4wave/sdk/world/world-state.js'
import { useAccessTypedHandle } from '@s4wave/web/hooks/useAccessTypedHandle.js'
import { useWorldQuery } from '@s4wave/web/hooks/useWorldQuery.js'

import { unixfsPin, type SourceKind } from './source-ref.js'

// The project sources a person can import: the Git Repos, Git Worktrees and
// UnixFS directories in this Space, and the immutable versions of the chosen
// one. The source list and a UnixFS root are watched while wanted, so a
// folder added, removed or changed elsewhere shows at once; nothing here
// reads host paths.

/** SourceOption is one Space object a project can be imported from. */
export interface SourceOption {
  key: string
  kind: SourceKind
}

/**
 * SpaceSource is one Space object that looks like a source: an importable
 * one, or a host volume, a UnixFS folder mounted from a computer's disk.
 * A host volume's contents change without a new root, so no pin can fix
 * them; it is listed only so a saved pin naming one can be refused by name.
 */
export interface SpaceSource {
  key: string
  kind: SourceKind | 'hostVolume'
}

/** PinOption is one immutable version of a source. */
export interface PinOption {
  pin: string
  label: string
}

/** Listing is a list read from the Space. */
export type Listing<T> =
  | { state: 'loading' }
  | { state: 'failed'; message: string; retry?: () => void }
  | { state: 'loaded'; items: T[] }

// sourceTypes maps each source-like Space object type to its kind.
const sourceTypes: [string, SpaceSource['kind']][] = [
  [RepoTypeID, 'repo'],
  [WorktreeTypeID, 'worktree'],
  [FSNodeTypeID, 'unixfs'],
  [FSObjectTypeID, 'unixfs'],
  [FSHostVolumeTypeID, 'hostVolume'],
]

// sameSources reports whether two sorted source lists are equal, so an
// unrelated World revision keeps the list a picker shows.
function sameSources(a: SpaceSource[] | null, b: SpaceSource[] | null) {
  if (a === b) return true
  if (!a || !b || a.length !== b.length) return false
  return a.every((s, i) => s.key === b[i].key && s.kind === b[i].kind)
}

// listing reads a Resource as a Listing.
function listing<T>(res: Resource<T[] | null>, wanted: boolean): Listing<T> {
  if (!wanted) return { state: 'loaded', items: [] }
  if (res.error)
    return { state: 'failed', message: res.error.message, retry: res.retry }
  if (!res.value) return { state: 'loading' }
  return { state: 'loaded', items: res.value }
}

/**
 * useSpaceSources watches this Space's source-like objects while wanted.
 * Each run reads one type index per source type, O(objects of those types),
 * and runs again only after a commit that changes one of those indexes.
 * Every hook wanting the list shares one watch of the World.
 */
export function useSpaceSources(
  worldState: Resource<IWorldState>,
  wanted: boolean,
): Listing<SpaceSource> {
  const res = useWorldQuery(
    worldState,
    async (world, signal) => {
      if (!wanted) return null
      const lists = await Promise.all(
        sourceTypes.map(async ([typeId, kind]) =>
          (await listObjectsWithType(world, typeId, signal)).map(
            (key): SpaceSource => ({ key, kind }),
          ),
        ),
      )
      return lists.flat().sort((a, b) => a.key.localeCompare(b.key))
    },
    [wanted],
    { key: wanted ? 'os/space-sources' : undefined, equals: sameSources },
  )
  return listing(res, wanted)
}

/** importable keeps the sources a project can be imported from. */
function importable(list: Listing<SpaceSource>): Listing<SourceOption> {
  if (list.state !== 'loaded') return list
  const items: SourceOption[] = []
  for (const s of list.items)
    if (s.kind !== 'hostVolume') items.push({ key: s.key, kind: s.kind })
  return { state: 'loaded', items }
}

/**
 * useProjectSources watches this Space's importable objects while wanted,
 * through the shared useSpaceSources watch.
 */
export function useProjectSources(
  worldState: Resource<IWorldState>,
  wanted: boolean,
): Listing<SourceOption> {
  return importable(useSpaceSources(worldState, wanted))
}

// short abbreviates a commit or hash for a label.
function short(hex: string): string {
  return hex.slice(0, 12)
}

// refPins lists a repo's branches, then tags, with HEAD first.
function refPins(refs: RefInfo[], tag: boolean): PinOption[] {
  return refs
    .filter((r) => r.commitHash)
    .sort((a, b) => Number(b.isHead ?? false) - Number(a.isHead ?? false))
    .map((r) => ({
      pin: r.commitHash ?? '',
      label: `${tag ? 'tag ' : ''}${r.name ?? ''} at ${short(r.commitHash ?? '')}`,
    }))
}

// RootReader reads the root hash of a Space object, as IWorldState does.
type RootReader = Pick<IWorldState, 'getObject'>

// rootHash reads a Space object's root hash, or none when the object or
// its root is missing.
async function rootHash(
  world: RootReader,
  key: string,
  signal: AbortSignal,
): Promise<Hash | undefined> {
  using object = await world.getObject(key, signal)
  if (!object) return undefined
  return (await object.getRootRef(signal)).rootRef?.rootRef?.hash ?? undefined
}

/**
 * worktreePins lists a Git Worktree's one immutable version: the root of
 * its checked-out workdir, which holds uncommitted changes too. Its head
 * commit is not a pin, because the workdir can drift from it; the Worker
 * refuses a pin that no longer matches the workdir. None without a workdir.
 */
export async function worktreePins(
  worktree: Pick<GitWorktreeHandle, 'getWorktreeInfo'>,
  world: RootReader,
  signal: AbortSignal,
): Promise<PinOption[]> {
  const info = await worktree.getWorktreeInfo(signal)
  const workdir = info.workdirObjectKey ?? ''
  if (!workdir) return []
  const hash = await rootHash(world, workdir, signal)
  if (!hash) return []
  const pin = unixfsPin(hash)
  const ref = info.checkedOutRef || 'head'
  return [{ pin, label: `Current files of ${ref}, ${short(pin)}` }]
}

/**
 * useSourcePins lists the immutable versions of one source: a Repo's branch
 * and tag commits, a Worktree's workdir root, or a UnixFS directory's root.
 */
export function useSourcePins(
  worldState: Resource<IWorldState>,
  source: SourceOption | undefined,
): Listing<PinOption> {
  const kind = source?.kind
  const repo = useAccessTypedHandle(
    worldState,
    kind === 'repo' ? (source?.key ?? null) : null,
    GitRepoHandle,
    RepoTypeID,
  )
  const worktree = useAccessTypedHandle(
    worldState,
    kind === 'worktree' ? (source?.key ?? null) : null,
    GitWorktreeHandle,
    WorktreeTypeID,
  )
  const repoPins = useResource(
    repo,
    async (handle, signal) => {
      if (!handle) return null
      const refs = await handle.listRefs(signal)
      return [
        ...refPins(refs.branches ?? [], false),
        ...refPins(refs.tags ?? [], true),
      ]
    },
    [],
  )
  const workdirPins = useResource(
    [worktree, worldState] as const,
    async ([handle, world], signal) => {
      if (!handle || !world) return null
      return worktreePins(handle, world, signal)
    },
    [],
  )
  // A UnixFS folder's root is watched: one object read per run, again after
  // each commit that changes the object, so a folder changed elsewhere
  // shows its new root and a stale pin reads as changed at once.
  const unixfsKey = kind === 'unixfs' ? (source?.key ?? '') : ''
  const unixfsPins = useWorldQuery(
    worldState,
    async (world, signal): Promise<PinOption[] | null> => {
      if (!unixfsKey) return null
      const hash = await rootHash(world, unixfsKey, signal)
      if (!hash) return []
      const pin = unixfsPin(hash)
      return [{ pin, label: `Current contents, ${short(pin)}` }]
    },
    [unixfsKey],
    {
      key: unixfsKey ? `os/unixfs-root:${unixfsKey}` : undefined,
      equals: (a, b) => a?.[0]?.pin === b?.[0]?.pin && a?.length === b?.length,
    },
  )
  if (!source) return { state: 'loaded', items: [] }
  if (kind === 'repo') return listing(repoPins, true)
  if (kind === 'worktree') return listing(workdirPins, true)
  return listing(unixfsPins, true)
}
