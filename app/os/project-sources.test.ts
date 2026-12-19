import { describe, expect, it } from 'vitest'

import {
  HashType,
  type Hash,
} from '@go/github.com/s4wave/spacewave/net/hash/hash.pb.js'
import type { GetWorktreeInfoResponse } from '@s4wave/sdk/git/worktree.pb.js'
import type { IWorldState } from '@s4wave/sdk/world/world-state.js'

import { worktreePins } from './project-sources.js'
import { unixfsPin } from './source-ref.js'

const head = '0123456789abcdef0123456789abcdef01234567'
const root: Hash = {
  hashType: HashType.HashType_BLAKE3,
  hash: new Uint8Array(32).fill(7),
}

// fakeWorld serves each object's root hash, and records each key read.
function fakeWorld(roots: Record<string, Hash>) {
  const reads: string[] = []
  const world = {
    getObject: async (key: string) => {
      reads.push(key)
      const hash = roots[key]
      if (!hash) return null
      return {
        getRootRef: async () => ({ rootRef: { rootRef: { hash } } }),
        [Symbol.dispose]: () => {},
      }
    },
  } as unknown as Pick<IWorldState, 'getObject'>
  return { world, reads }
}

const worktree = (info: GetWorktreeInfoResponse) => ({
  getWorktreeInfo: async () => info,
})

describe('worktreePins', () => {
  it('pins a worktree by its workdir root, never its head commit', async () => {
    const { world, reads } = fakeWorld({ 'fs/wt-workdir': root })
    const pins = await worktreePins(
      worktree({
        workdirObjectKey: 'fs/wt-workdir',
        checkedOutRef: 'master',
        headCommitHash: head,
        hasWorkdir: true,
      }),
      world,
      new AbortController().signal,
    )
    expect(reads).toEqual(['fs/wt-workdir'])
    expect(pins).toEqual([
      {
        pin: unixfsPin(root),
        label: `Current files of master, ${unixfsPin(root).slice(0, 12)}`,
      },
    ])
    expect(pins[0].pin).not.toBe(head)
  })

  it('offers no pin without a workdir or its root', async () => {
    const { world } = fakeWorld({})
    const signal = new AbortController().signal
    expect(
      await worktreePins(worktree({ headCommitHash: head }), world, signal),
    ).toEqual([])
    expect(
      await worktreePins(
        worktree({ workdirObjectKey: 'fs/gone', headCommitHash: head }),
        world,
        signal,
      ),
    ).toEqual([])
  })
})
