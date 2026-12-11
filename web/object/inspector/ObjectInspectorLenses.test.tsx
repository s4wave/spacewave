import {
  cleanup,
  fireEvent,
  render,
  screen,
  waitFor,
} from '@testing-library/react'
import { afterEach, describe, expect, it, vi } from 'vitest'

import type { Resource } from '@aptre/bldr-sdk/hooks/useResource.js'
import type { IWorldState } from '@s4wave/sdk/world/world-state.js'
import {
  ObjectChangeKind,
  type InspectObjectStorageResponse,
  type ListObjectChangelogResponse,
  type ObjectChangelogEntry,
} from '@s4wave/sdk/world/world.pb.js'

import { ObjectHistoryLens } from './ObjectHistoryLens.js'
import { ObjectStorageLens } from './ObjectStorageLens.js'

// worldWith is a live World whose inspector reads answer with the given spies.
function worldWith(state: Partial<IWorldState>): Resource<IWorldState> {
  return {
    value: state as IWorldState,
    loading: false,
    error: null,
    retry: () => {},
  }
}

// offlineWorld is a World whose connection dropped.
const offlineWorld: Resource<IWorldState> = {
  value: null,
  loading: false,
  error: new Error('offline'),
  last: null,
  retry: () => {},
}

// entry is one recorded change numbered seqno.
function entry(seqno: number): ObjectChangelogEntry {
  return {
    seqno: BigInt(seqno),
    changeKind: ObjectChangeKind.SET,
    undoComplete: true,
    summary: `Change ${seqno}`,
    changeCount: 1,
    objectRev: BigInt(seqno),
  }
}

describe('ObjectStorageLens', () => {
  afterEach(() => {
    cleanup()
    vi.restoreAllMocks()
  })

  it('reports an object available offline with its counts', async () => {
    const inspect = vi.fn(async (): Promise<InspectObjectStorageResponse> => ({
      storedBlocks: 12n,
      storedBytes: 2048n,
      missingCount: 0n,
      offlineComplete: true,
    }))
    render(
      <ObjectStorageLens
        world={worldWith({ inspectObjectStorage: inspect })}
        objectKey="obj/a"
        offline={false}
      />,
    )

    await screen.findByText('Available offline')
    expect(inspect).toHaveBeenCalledWith(
      { objectKey: 'obj/a', fetchMissing: false },
      expect.anything(),
    )
    expect(screen.getByText('12')).toBeDefined()
    expect(screen.getByText('2.0 KB')).toBeDefined()
    expect(screen.queryByRole('button', { name: 'Fetch missing' })).toBeNull()
  })

  it('lists missing blocks and fetches them from peers', async () => {
    const inspect = vi.fn(
      async (req: {
        fetchMissing?: boolean
      }): Promise<InspectObjectStorageResponse> =>
        req.fetchMissing
          ? {
              storedBlocks: 5n,
              storedBytes: 100n,
              offlineComplete: true,
              fetchedBlocks: 2n,
            }
          : {
              storedBlocks: 3n,
              storedBytes: 60n,
              missingCount: 2n,
              missingRefs: ['ref1', 'ref2'],
            },
    )
    render(
      <ObjectStorageLens
        world={worldWith({
          inspectObjectStorage: inspect as IWorldState['inspectObjectStorage'],
        })}
        objectKey="obj/a"
        offline={false}
      />,
    )

    await screen.findByText('2 missing blocks')
    const list = screen.getByRole('list', { name: 'Missing blocks' })
    expect(list.textContent).toContain('ref1')
    expect(list.textContent).toContain('ref2')
    expect(
      screen.getByRole('button', { name: 'Copy missing block refs' }),
    ).toBeDefined()

    fireEvent.click(screen.getByRole('button', { name: 'Fetch missing' }))
    await screen.findByText('Available offline')
    expect(screen.getByText('Fetched 2 blocks from peers.')).toBeDefined()
    expect(inspect).toHaveBeenLastCalledWith(
      { objectKey: 'obj/a', fetchMissing: true },
      expect.anything(),
    )
  })

  it('notes a walk cut short at the block limit', async () => {
    const inspect = vi.fn(async (): Promise<InspectObjectStorageResponse> => ({
      storedBlocks: 10000n,
      storedBytes: 1n,
      truncated: true,
    }))
    render(
      <ObjectStorageLens
        world={worldWith({ inspectObjectStorage: inspect })}
        objectKey="obj/a"
        offline={false}
      />,
    )

    await screen.findByText(/Checked the first 10,000 blocks/)
    expect(screen.queryByText('Available offline')).toBeNull()
  })

  it('hides Fetch missing while offline', async () => {
    const inspect = vi.fn(async (): Promise<InspectObjectStorageResponse> => ({
      storedBlocks: 1n,
      missingCount: 1n,
      missingRefs: ['ref1'],
    }))
    render(
      <ObjectStorageLens
        world={worldWith({ inspectObjectStorage: inspect })}
        objectKey="obj/a"
        offline={true}
      />,
    )

    await screen.findByText('1 missing block')
    expect(screen.queryByRole('button', { name: 'Fetch missing' })).toBeNull()
  })

  it('says offline before the storage read arrives', () => {
    render(<ObjectStorageLens world={offlineWorld} objectKey="obj/a" offline />)
    expect(screen.getByText('Offline: reconnecting')).toBeDefined()
  })

  it('retries a failed storage read', async () => {
    const inspect = vi
      .fn<IWorldState['inspectObjectStorage']>()
      .mockRejectedValueOnce(new Error('read failed'))
      .mockResolvedValue({ storedBlocks: 1n, offlineComplete: true })
    render(
      <ObjectStorageLens
        world={worldWith({ inspectObjectStorage: inspect })}
        objectKey="obj/a"
        offline={false}
      />,
    )

    await screen.findByText('Could not check storage')
    fireEvent.click(screen.getByRole('button', { name: 'Retry' }))
    await screen.findByText('Available offline')
  })
})

describe('ObjectHistoryLens', () => {
  afterEach(() => {
    cleanup()
    vi.restoreAllMocks()
  })

  it('pages through the history with Load more', async () => {
    const list = vi.fn(
      async (req: {
        beforeSeqno?: bigint
      }): Promise<ListObjectChangelogResponse> =>
        req.beforeSeqno
          ? { entries: [entry(9), entry(8)], nextCursor: 0n }
          : {
              entries: [entry(12), { ...entry(10), undoComplete: false }],
              nextCursor: 10n,
            },
    )
    render(
      <ObjectHistoryLens
        world={worldWith({
          listObjectChangelog: list as IWorldState['listObjectChangelog'],
        })}
        objectKey="obj/a"
        offline={false}
      />,
    )

    await screen.findByText('Change 12')
    expect(screen.getByText('Partial record')).toBeDefined()
    expect(list).toHaveBeenCalledWith(
      { objectKey: 'obj/a', beforeSeqno: 0n, limit: 25 },
      expect.anything(),
    )

    fireEvent.click(screen.getByRole('button', { name: 'Load more' }))
    await screen.findByText('Change 8')
    expect(screen.getByText('Change 12')).toBeDefined()
    expect(list).toHaveBeenLastCalledWith(
      { objectKey: 'obj/a', beforeSeqno: 10n, limit: 25 },
      expect.anything(),
    )
    expect(screen.queryByRole('button', { name: 'Load more' })).toBeNull()
  })

  it('keeps the rows shown when a later page fails', async () => {
    const list = vi
      .fn<IWorldState['listObjectChangelog']>()
      .mockResolvedValueOnce({ entries: [entry(12)], nextCursor: 12n })
      .mockRejectedValueOnce(new Error('read failed'))
      .mockResolvedValue({ entries: [entry(11)], nextCursor: 0n })
    render(
      <ObjectHistoryLens
        world={worldWith({ listObjectChangelog: list })}
        objectKey="obj/a"
        offline={false}
      />,
    )

    await screen.findByText('Change 12')
    fireEvent.click(screen.getByRole('button', { name: 'Load more' }))
    await screen.findByText('Could not load history')
    expect(screen.getByText('Change 12')).toBeDefined()

    fireEvent.click(screen.getByRole('button', { name: 'Retry' }))
    await screen.findByText('Change 11')
  })

  it('says when the Space keeps no history', async () => {
    const list = vi.fn(async (): Promise<ListObjectChangelogResponse> => ({
      changelogDisabled: true,
    }))
    render(
      <ObjectHistoryLens
        world={worldWith({ listObjectChangelog: list })}
        objectKey="obj/a"
        offline={false}
      />,
    )
    await screen.findByText('This Space keeps no change history.')
  })

  it('says when no changes are recorded', async () => {
    const list = vi.fn(async (): Promise<ListObjectChangelogResponse> => ({
      entries: [],
    }))
    render(
      <ObjectHistoryLens
        world={worldWith({ listObjectChangelog: list })}
        objectKey="obj/a"
        offline={false}
      />,
    )
    await screen.findByText('No changes recorded.')
  })

  it('says offline before the history arrives', async () => {
    render(<ObjectHistoryLens world={offlineWorld} objectKey="obj/a" offline />)
    await waitFor(() => {
      expect(screen.getByText('Offline: reconnecting')).toBeDefined()
    })
  })
})
