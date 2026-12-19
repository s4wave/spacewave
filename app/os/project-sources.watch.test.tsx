import { act, cleanup, renderHook, waitFor } from '@testing-library/react'
import { afterEach, describe, expect, it, vi } from 'vitest'

import type { Resource } from '@aptre/bldr-sdk/hooks/useResource.js'
import { RepoTypeID } from '@go/github.com/s4wave/spacewave/db/git/block/git_typeid.pb.js'
import {
  FSHostVolumeTypeID,
  FSNodeTypeID,
} from '@go/github.com/s4wave/spacewave/db/unixfs/block/fstree_typeid.pb.js'
import {
  HashType,
  type Hash,
} from '@go/github.com/s4wave/spacewave/net/hash/hash.pb.js'
import type { SkiffOSWorkspace } from '@go/github.com/s4wave/spacewave/os/workspace/workspace.pb.js'
import type { WorldQuery } from '@s4wave/sdk/world/world-query.js'
import type { IWorldState } from '@s4wave/sdk/world/world-state.js'

// h is the fake Space: its typed objects and folder roots. commit() moves
// the World to its next revision, and every open watch runs its query
// again, as watchWorldQuery does after a commit touching what it read.
const h = vi.hoisted(() => {
  const waiters = new Set<() => void>()
  return {
    types: {} as Record<string, string[]>,
    roots: {} as Record<string, number>,
    keys: [] as (string | undefined)[],
    // world is the live World the watch reads, set once hashOf is defined.
    world: undefined as unknown as IWorldState,
    waiters,
    commit() {
      for (const w of waiters) w()
    },
  }
})

vi.mock('@s4wave/sdk/world/world-query.js', () => ({
  watchWorldQuery: async function* (
    _engine: unknown,
    query: WorldQuery<unknown>,
    signal: AbortSignal,
    key?: string,
  ) {
    h.keys.push(key)
    const world = h.world
    for (let seqno = 1n; !signal.aborted; seqno++) {
      yield { seqno, value: await query(world, signal) }
      await new Promise<void>((resolve) => {
        const done = () => {
          h.waiters.delete(done)
          resolve()
        }
        h.waiters.add(done)
        signal.addEventListener('abort', done)
      })
    }
  },
}))

vi.mock('@s4wave/sdk/world/types/types.js', () => ({
  listObjectsWithType: async (_world: unknown, typeId: string) => [
    ...(h.types[typeId] ?? []),
  ],
}))

import { downloadsText } from './downloads-pin.js'
import { useProjectSources, useSpaceSources } from './project-sources.js'
import { unixfsPin } from './source-ref.js'
import { useDownloadsPicker } from './useDownloadsPicker.js'

function hashOf(n: number): Hash {
  return {
    hashType: HashType.HashType_BLAKE3,
    hash: new Uint8Array(32).fill(n),
  }
}

// The live World reads each folder's root from h.roots.
h.world = {
  getEngine: () => ({}),
  getObject: async (key: string) => {
    const n = h.roots[key]
    if (n === undefined) return null
    return {
      getRootRef: async () => ({ rootRef: { rootRef: { hash: hashOf(n) } } }),
      [Symbol.dispose]: () => {},
    }
  },
} as unknown as IWorldState

const world: Resource<IWorldState> = {
  value: h.world,
  loading: false,
  error: null,
  retry: () => {},
}

afterEach(() => {
  cleanup()
  h.types = {}
  h.roots = {}
  h.keys = []
})

describe('source watch', () => {
  it('shows a folder added after the picker opened, never a host volume to import', async () => {
    h.types = {
      [RepoTypeID]: ['git/skiffos'],
      [FSHostVolumeTypeID]: ['fs/host'],
    }
    const { result } = renderHook(() => ({
      space: useSpaceSources(world, true),
      project: useProjectSources(world, true),
    }))
    await waitFor(() => expect(result.current.project.state).toBe('loaded'))
    expect(result.current.space).toEqual({
      state: 'loaded',
      items: [
        { key: 'fs/host', kind: 'hostVolume' },
        { key: 'git/skiffos', kind: 'repo' },
      ],
    })
    expect(result.current.project).toEqual({
      state: 'loaded',
      items: [{ key: 'git/skiffos', kind: 'repo' }],
    })
    // Both hooks share one watch of the World.
    expect(new Set(h.keys)).toEqual(new Set(['os/space-sources']))

    h.types[FSNodeTypeID] = ['fs/dl']
    act(() => h.commit())
    await waitFor(() =>
      expect(result.current.project).toEqual({
        state: 'loaded',
        items: [
          { key: 'fs/dl', kind: 'unixfs' },
          { key: 'git/skiffos', kind: 'repo' },
        ],
      }),
    )
  })

  it('reads nothing while unwanted', async () => {
    const { result } = renderHook(() => useProjectSources(world, false))
    expect(result.current).toEqual({ state: 'loaded', items: [] })
    expect(h.keys.every((k) => k === undefined)).toBe(true)
  })
})

describe('offline downloads watch', () => {
  const base: SkiffOSWorkspace = { name: 'Lab VM', board: 'intel/x64' }

  it('refuses a pin naming a host volume', async () => {
    h.types = { [FSHostVolumeTypeID]: ['fs/host'] }
    h.roots = { 'fs/host': 1 }
    const ws = {
      ...base,
      downloadsSourceKey: 'fs/host',
      downloadsRevision: unixfsPin(hashOf(1)),
    }
    const { result } = renderHook(() => useDownloadsPicker(world, ws, true))
    await waitFor(() => expect(result.current.check.kind).toBe('problem'))
    expect(result.current.check).toMatchObject({ problem: 'hostVolume' })
    expect(downloadsText(result.current.check)).toMatch(/computer's disk/)
    // A host volume is never offered as a downloads folder.
    expect(result.current.folders).toEqual({ state: 'loaded', items: [] })
  })

  it('reads a pinned folder changed elsewhere as changed, offering its new root', async () => {
    h.types = { [FSNodeTypeID]: ['fs/dl'] }
    h.roots = { 'fs/dl': 1 }
    const ws = {
      ...base,
      downloadsSourceKey: 'fs/dl',
      downloadsRevision: unixfsPin(hashOf(1)),
    }
    const { result } = renderHook(() => useDownloadsPicker(world, ws, true))
    await waitFor(() => expect(result.current.check.kind).toBe('ready'))

    h.roots['fs/dl'] = 2
    act(() => h.commit())
    await waitFor(() =>
      expect(result.current.check).toMatchObject({
        kind: 'problem',
        problem: 'changed',
        current: unixfsPin(hashOf(2)),
      }),
    )
  })
})
