import { afterEach, beforeEach, describe, expect, it, vi } from 'vitest'
import { cleanup, renderHook } from '@testing-library/react'

import type { Resource } from '@aptre/bldr-sdk/hooks/useResource.js'
import { DeviceAvailabilityState } from '@s4wave/sdk/device/device.pb.js'
import { DeviceCapabilityState } from '@s4wave/sdk/device/device.pb.js'
import { DeviceTypeID } from '@s4wave/sdk/device/device_typeid.pb.js'
import { FlowgraphPlacementKind } from '@s4wave/sdk/flowgraph/flowgraph.pb.js'
import { FlowgraphTypeID } from '@s4wave/sdk/flowgraph/flowgraph_typeid.pb.js'
import type { IWorldState } from '@s4wave/sdk/world/world-state.js'

import { useLinkedFolder } from './useLinkedFolder.js'

type Query = (world: unknown, signal: AbortSignal) => Promise<unknown>

const h = vi.hoisted(() => ({
  control: null as unknown,
  query: null as null | Query,
  queryKey: '',
  accessed: [] as Array<{ key: string | null; typeId: string | undefined }>,
  graph: null as unknown,
  device: null as unknown,
  peerId: 'peer-linker',
  providerId: 'spacewave',
  hold: 'none' as 'none' | 'storage' | 'spending',
}))

vi.mock('@s4wave/web/hooks/useWorldQuery.js', () => ({
  useWorldQuery: (
    _ws: unknown,
    query: Query,
    _deps: unknown[],
    opts: { key: string },
  ) => {
    h.query = query
    h.queryKey = opts.key
    return { value: h.control, loading: false, error: null }
  },
}))

vi.mock('@s4wave/web/hooks/useAccessTypedHandle.js', () => ({
  useAccessTypedHandle: (
    _ws: unknown,
    key: string | null,
    _cls: unknown,
    typeId?: string,
  ) => {
    h.accessed.push({ key, typeId })
    return { value: key ? { typeId } : null, loading: false, error: null }
  },
}))

vi.mock('@aptre/bldr-sdk/hooks/useStreamingResource.js', () => ({
  useStreamingResource: (parent: { value: { typeId?: string } | null }) => {
    const typeId = parent.value?.typeId
    const value =
      typeId === 'flowgraph' ? h.graph : typeId === 'device' ? h.device : null
    return { value, loading: false, error: null }
  },
}))

vi.mock('@s4wave/web/hooks/useSessionInfo.js', () => ({
  useSessionInfo: () => ({ peerId: h.peerId, providerId: h.providerId }),
}))

vi.mock('@s4wave/app/session/session-sync-status-context.js', () => ({
  useSessionSyncSummary: () => ({ uploadHold: h.hold }),
}))

vi.mock('@s4wave/sdk/flowgraph/flowgraph_typeid.pb.js', () => ({
  FlowgraphTypeID: 'flowgraph',
}))

vi.mock('@s4wave/sdk/device/device_typeid.pb.js', () => ({
  DeviceTypeID: 'device',
}))

const worldState = {} as Resource<IWorldState>

// linkedGraph is a Flowgraph holding one linked-folder node placed on a
// Device.
function linkedGraph(typeId = 'unixfs/linked-folder') {
  return {
    state: {
      nodes: {
        'link-1': {
          typeId,
          parameters: { folder: '/Users/me/Photos', path: 'photos' },
        },
      },
    },
    placements: {
      'link-1': {
        copies: [
          { kind: FlowgraphPlacementKind.DEVICE, objectKey: 'device/studio' },
        ],
      },
    },
  }
}

// deviceAvailability is the placed Device with the node's capability.
function deviceAvailability(
  state = DeviceCapabilityState.ACTIVE,
  detail = 'indexing; 12 files, 3000 bytes',
  online = true,
) {
  return {
    state: online
      ? DeviceAvailabilityState.ONLINE
      : DeviceAvailabilityState.OFFLINE,
    device: {
      peerId: 'peer-linker',
      label: 'Studio Mac',
      capabilities: [
        { id: 'flowgraph-node/flowgraph/other/link-1', state: 0, detail: '' },
        { id: 'flowgraph-node/flowgraph/photos/link-1', state, detail },
      ],
    },
  }
}

describe('useLinkedFolder', () => {
  beforeEach(() => {
    h.control = { flowgraphKey: 'flowgraph/photos', nodeId: 'link-1' }
    h.query = null
    h.accessed = []
    h.graph = linkedGraph()
    h.device = deviceAvailability()
    h.peerId = 'peer-linker'
    h.providerId = 'spacewave'
    h.hold = 'none'
  })

  afterEach(() => {
    cleanup()
  })

  it('looks up the controls edge ending at the Drive', async () => {
    renderHook(() => useLinkedFolder(worldState, 'drive/main'))
    expect(h.queryKey).toBe('linked-folder-control/drive/main')

    const lookupGraphQuads = vi.fn(async () => ({
      quads: [
        {
          subject: '<flowgraph/photos>',
          predicate: '<flowgraph/controls>',
          obj: '<drive/main>',
          label: '"link-1"',
        },
      ],
    }))
    const signal = new AbortController().signal
    const ref = await h.query?.({ lookupGraphQuads }, signal)
    expect(lookupGraphQuads).toHaveBeenCalledWith(
      undefined,
      '<flowgraph/controls>',
      '<drive/main>',
      undefined,
      1,
      signal,
    )
    expect(ref).toEqual({ flowgraphKey: 'flowgraph/photos', nodeId: 'link-1' })

    lookupGraphQuads.mockResolvedValueOnce({ quads: [] })
    expect(await h.query?.({ lookupGraphQuads }, signal)).toBeNull()
  })

  it('follows the Flowgraph to the placed Device and its capability', () => {
    const { result } = renderHook(() =>
      useLinkedFolder(worldState, 'drive/main'),
    )
    expect(h.accessed).toContainEqual({
      key: 'flowgraph/photos',
      typeId: FlowgraphTypeID,
    })
    expect(h.accessed).toContainEqual({
      key: 'device/studio',
      typeId: DeviceTypeID,
    })
    expect(result.current).toEqual({
      folder: '/Users/me/Photos',
      dest: 'photos',
      providerId: 'spacewave',
      observation: {
        linker: true,
        online: true,
        node: { kind: 'indexing', files: 12, bytes: 3000 },
        hold: 'none',
        deviceName: 'Studio Mac',
        cloud: true,
      },
    })
  })

  it('carries the session upload hold only on the linking Device', () => {
    h.hold = 'storage'
    const linker = renderHook(() => useLinkedFolder(worldState, 'drive/main'))
    expect(linker.result.current?.observation.hold).toBe('storage')

    h.peerId = 'peer-member'
    const member = renderHook(() => useLinkedFolder(worldState, 'drive/main'))
    expect(member.result.current?.observation).toMatchObject({
      linker: false,
      hold: 'none',
    })
  })

  it('reads an asleep Device and a rejected root', () => {
    h.device = deviceAvailability(
      DeviceCapabilityState.REJECTED,
      'folder root changed',
      false,
    )
    h.providerId = 'local'
    const { result } = renderHook(() =>
      useLinkedFolder(worldState, 'drive/main'),
    )
    expect(result.current?.observation).toMatchObject({
      online: false,
      node: { kind: 'rejected' },
      cloud: false,
    })
  })

  it('returns null without a linked-folder node', () => {
    h.control = null
    expect(
      renderHook(() => useLinkedFolder(worldState, 'drive/main')).result
        .current,
    ).toBeNull()

    h.control = { flowgraphKey: 'flowgraph/photos', nodeId: 'link-1' }
    h.graph = linkedGraph('unixfs/other')
    expect(
      renderHook(() => useLinkedFolder(worldState, 'drive/main')).result
        .current,
    ).toBeNull()
  })
})
