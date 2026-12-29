import { afterEach, describe, expect, it, vi } from 'vitest'
import {
  cleanup,
  fireEvent,
  render,
  screen,
  waitFor,
} from '@testing-library/react'

import type { Resource } from '@aptre/bldr-sdk/hooks/useResource.js'
import { DeviceAvailabilityState } from '@s4wave/sdk/device/device.pb.js'
import { Flowgraph } from '@s4wave/sdk/flowgraph/flowgraph.pb.js'
import { readObjectUses } from '@s4wave/sdk/flowgraph/object-uses.js'
import type { IWorldState } from '@s4wave/sdk/world/world-state.js'

const mocks = vi.hoisted(() => {
  const watchCamera = vi.fn()
  const handleResource = {
    value: {
      watchCamera,
      watchFrames: async function* () {},
    },
    loading: false,
    error: null,
    retry: vi.fn(),
  }
  return {
    navigateToObjects: vi.fn(),
    watchCamera,
    handleResource,
  }
})

vi.mock('@s4wave/web/contexts/space-container-context.js', () => ({
  SpaceContainerContext: {
    useContext: () => ({
      navigateToObjects: mocks.navigateToObjects,
    }),
  },
}))

vi.mock('@s4wave/web/hooks/useAccessTypedHandle.js', () => ({
  useAccessTypedHandle: () => mocks.handleResource,
}))

vi.mock('@s4wave/web/object/object-viewer-context.js', () => ({
  useObjectName: () => {},
}))

vi.mock('../frame/FrameView.js', () => ({
  FrameView: ({
    device,
    onOpenFlowgraph,
  }: {
    device?: string
    onOpenFlowgraph?: () => void
  }) => (
    <div>
      <span>{device ?? ''}</span>
      {onOpenFlowgraph ? (
        <button type="button" onClick={onOpenFlowgraph}>
          Open in Flowgraph
        </button>
      ) : null}
    </div>
  ),
}))

import { CameraViewer } from './CameraViewer.js'

const cameraObjectInfo = {
  info: {
    case: 'worldObjectInfo' as const,
    value: {
      objectKey: 'cameras/front-door',
      objectType: 'camera',
    },
  },
}

function worldResource(world: Partial<IWorldState>): Resource<IWorldState> {
  return {
    value: world as IWorldState,
    loading: false,
    error: null,
    retry: vi.fn(),
  }
}

describe('CameraViewer Flowgraph authorization', () => {
  afterEach(() => {
    cleanup()
    vi.clearAllMocks()
  })

  it('hides Open in Flowgraph when the capability Flowgraph is restricted', async () => {
    mocks.watchCamera.mockImplementation(async function* () {
      yield {
        camera: {
          name: 'Front Door',
          capabilityId: 'flowgraph-node/flowgraph/secret/cam',
        },
        device: {
          state: DeviceAvailabilityState.ONLINE,
          device: { peerId: 'peer-1', label: 'edge-1' },
        },
      }
    })

    const getObjectBodies = vi
      .fn()
      .mockRejectedValue(new Error('permission denied: flowgraph/secret'))
    const listObjectsWithType = vi.fn().mockResolvedValue([])
    const lookupGraphQuads = vi.fn().mockResolvedValue({ quads: [] })

    render(
      <CameraViewer
        objectInfo={cameraObjectInfo}
        worldState={worldResource({
          getObjectBodies,
          listObjectsWithType,
          lookupGraphQuads,
        })}
      />,
    )

    await waitFor(() => {
      expect(getObjectBodies).toHaveBeenCalledWith(
        ['flowgraph/secret'],
        expect.anything(),
      )
    })
    await waitFor(() => {
      expect(listObjectsWithType).toHaveBeenCalled()
    })
    expect(
      screen.queryByRole('button', { name: 'Open in Flowgraph' }),
    ).toBeNull()
    expect(mocks.navigateToObjects).not.toHaveBeenCalled()
  })

  it('shows Open in Flowgraph only after verifying World access to the capability Flowgraph', async () => {
    mocks.watchCamera.mockImplementation(async function* () {
      yield {
        camera: {
          name: 'Lobby',
          capabilityId: 'flowgraph-node/flowgraph/public/cam',
        },
        device: {
          state: DeviceAvailabilityState.ONLINE,
          device: { peerId: 'peer-2', label: 'edge-2' },
        },
      }
    })

    const graphBody = Flowgraph.toBinary({
      name: 'Public Pipeline',
      nodes: { cam: { typeId: 'camera' } },
    })
    const getObjectBodies = vi.fn().mockResolvedValue([
      {
        objectKey: 'flowgraph/public',
        exists: true,
        body: graphBody,
      },
    ])
    const lookupGraphQuads = vi.fn().mockResolvedValue({ quads: [] })

    render(
      <CameraViewer
        objectInfo={cameraObjectInfo}
        worldState={worldResource({
          getObjectBodies,
          listObjectsWithType: vi.fn().mockResolvedValue([]),
          lookupGraphQuads,
        })}
      />,
    )

    const btn = await screen.findByRole('button', {
      name: 'Open in Flowgraph',
    })
    fireEvent.click(btn)
    expect(mocks.navigateToObjects).toHaveBeenCalledWith([
      'flowgraph/public/-/node/cam',
    ])
  })

  it('readObjectUses hides restricted errors from getObjectBodies and lookupGraphQuads', async () => {
    const world = {
      listObjectsWithType: vi.fn().mockResolvedValue(['flowgraph/restricted']),
      getObjectBodies: vi
        .fn()
        .mockRejectedValue(new Error('permission denied')),
      lookupGraphQuads: vi.fn().mockRejectedValue(new Error('forbidden')),
    } as unknown as IWorldState

    const uses = await readObjectUses(world, 'cameras/front-door')
    expect(uses).toEqual([])
  })
})
