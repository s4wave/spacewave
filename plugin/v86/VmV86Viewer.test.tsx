import {
  cleanup,
  fireEvent,
  render,
  screen,
  waitFor,
} from '@testing-library/react'
import { afterEach, beforeEach, describe, expect, it, vi } from 'vitest'

import { SetV86StateOp, VmState, VmV86 } from '@s4wave/sdk/vm/v86.pb.js'
import type { IWorldState } from '@s4wave/sdk/world/world-state.js'

const mockContents = vi.hoisted(() => ({
  setProcessBinding: vi.fn().mockResolvedValue({}),
}))
const mockContentsResourceState = vi.hoisted(() => ({
  value: mockContents as typeof mockContents | null,
}))
const mockVmResource = vi.hoisted(() => ({
  value: null as VmV86 | null,
  loading: false,
  error: null as Error | null,
  retry: vi.fn(),
}))

const serialChannels: Array<{
  onmessage: ((event: MessageEvent) => void) | null
}> = []

vi.mock('@aptre/bldr-sdk/hooks/useResource.js', async () => {
  const actual = await vi.importActual<
    typeof import('@aptre/bldr-sdk/hooks/useResource.js')
  >('@aptre/bldr-sdk/hooks/useResource.js')
  return {
    ...actual,
    useResourceValue: () => mockContentsResourceState.value,
  }
})

vi.mock('@aptre/bldr-sdk/hooks/useStreamingResource.js', () => ({
  useStreamingResource: () => mockVmResource,
}))
vi.mock('@s4wave/web/contexts/contexts.js', () => ({
  SpaceContentsContext: {
    useContext: () => mockContents,
  },
}))

vi.mock('@xterm/xterm', () => ({
  Terminal: class {
    loadAddon = vi.fn()
    open = vi.fn()
    onData = vi.fn(() => ({ dispose: vi.fn() }))
    write = vi.fn()
    dispose = vi.fn()
  },
}))

vi.mock('@xterm/addon-fit', () => ({
  FitAddon: class {
    fit = vi.fn()
  },
}))

vi.mock('@aptre/v86/screen', () => ({
  ScreenAdapter: class {
    destroy = vi.fn()
  },
}))

vi.mock('@s4wave/sdk/world/types/types.js', () => ({
  listObjectsWithType: vi.fn(() => Promise.resolve([])),
}))

import VmV86Viewer from './VmV86Viewer.js'

function disposable<T extends object>(
  value: T,
): T & {
  [Symbol.dispose]: () => void
} {
  return {
    ...value,
    [Symbol.dispose]: () => undefined,
  }
}

function buildWorld(vm: VmV86) {
  mockVmResource.value = vm
  const applyWorldOp = vi.fn<IWorldState['applyWorldOp']>(() =>
    Promise.resolve({ seqno: 0n, sysErr: false }),
  )
  // world fakes only the calls the viewer makes.
  const world = {
    getObject: vi.fn(() =>
      Promise.resolve(
        disposable({
          accessWorldState: vi.fn(() =>
            Promise.resolve(
              disposable({
                getBlock: vi.fn(() =>
                  Promise.resolve({
                    found: true,
                    data: VmV86.toBinary(vm),
                  }),
                ),
              }),
            ),
          ),
        }),
      ),
    ),
    lookupGraphQuads: vi.fn(() => Promise.resolve({ quads: [] })),
    applyWorldOp,
  } as unknown as IWorldState
  return { world, applyWorldOp }
}

describe('VmV86Viewer', () => {
  beforeEach(() => {
    mockContentsResourceState.value = mockContents
    serialChannels.length = 0
    vi.stubGlobal(
      'BroadcastChannel',
      class {
        onmessage: ((event: MessageEvent) => void) | null = null
        constructor(public name: string) {
          serialChannels.push(this)
        }
        postMessage = vi.fn()
        close = vi.fn()
      },
    )
    vi.stubGlobal(
      'ResizeObserver',
      class {
        observe = vi.fn()
        disconnect = vi.fn()
      },
    )
  })

  afterEach(() => {
    cleanup()
    vi.unstubAllGlobals()
    vi.clearAllMocks()
  })

  it('does not cover a running quiet VM with a boot loading state', async () => {
    const { world } = buildWorld(
      VmV86.create({
        state: VmState.VmState_RUNNING,
        observedState: VmState.VmState_RUNNING,
      }),
    )

    render(
      <VmV86Viewer
        objectInfo={{
          info: {
            case: 'worldObjectInfo',
            value: { objectKey: 'vm/v86/test', objectType: 'vm/v86' },
          },
        }}
        worldState={{
          value: world,
          loading: false,
          error: null,
          retry: vi.fn(),
        }}
      />,
    )

    expect(screen.queryByRole('status')).toBeNull()
    serialChannels[0]?.onmessage?.({
      data: { dir: 'out', byte: 10 },
    } as MessageEvent)
    await waitFor(() => expect(screen.queryByRole('status')).toBeNull())
  })

  it('holds the view until the VM record loads', () => {
    const { world } = buildWorld(VmV86.create({ name: 'Loaded name' }))
    mockVmResource.value = null

    render(
      <VmV86Viewer
        objectInfo={{
          info: {
            case: 'worldObjectInfo',
            value: { objectKey: 'vm/v86/test', objectType: 'vm/v86' },
          },
        }}
        worldState={{
          value: world,
          loading: false,
          error: null,
          retry: vi.fn(),
        }}
      />,
    )

    // The viewer waits for the VM record and offers no Start yet.
    expect(screen.getByText('Loading the virtual machine')).toBeDefined()
    expect(screen.queryByText('vm/v86/test')).toBeNull()
    expect(screen.queryByRole('button', { name: 'Start' })).toBeNull()
  })

  it('shows the stored runtime error and resets before start is available', async () => {
    const { world, applyWorldOp } = buildWorld(
      VmV86.create({
        state: VmState.VmState_RUNNING,
        observedState: VmState.VmState_ERROR,
        errorMessage: 'missing V86 BIOS image',
      }),
    )

    render(
      <VmV86Viewer
        objectInfo={{
          info: {
            case: 'worldObjectInfo',
            value: { objectKey: 'vm/v86/test', objectType: 'vm/v86' },
          },
        }}
        worldState={{
          value: world,
          loading: false,
          error: null,
          retry: vi.fn(),
        }}
      />,
    )

    expect(
      await screen.findByText('The virtual machine stopped with an error.'),
    ).toBeDefined()
    expect(screen.getByText('missing V86 BIOS image')).toBeDefined()
    expect(screen.queryByRole('button', { name: 'Start' })).toBeNull()

    fireEvent.click(screen.getByRole('button', { name: 'Reset' }))

    await waitFor(() => {
      expect(applyWorldOp).toHaveBeenCalled()
    })
    const [, opData] = applyWorldOp.mock.calls[0]
    const op = SetV86StateOp.fromBinary(opData)
    expect(op.objectKey).toBe('vm/v86/test')
    expect(op.state ?? VmState.VmState_STOPPED).toBe(VmState.VmState_STOPPED)
  })

  it('approves the process binding before requesting start', async () => {
    const { world, applyWorldOp } = buildWorld(
      VmV86.create({
        state: VmState.VmState_STOPPED,
      }),
    )

    render(
      <VmV86Viewer
        objectInfo={{
          info: {
            case: 'worldObjectInfo',
            value: { objectKey: 'vm/v86/test', objectType: 'vm/v86' },
          },
        }}
        worldState={{
          value: world,
          loading: false,
          error: null,
          retry: vi.fn(),
        }}
      />,
    )

    fireEvent.click(await screen.findByRole('button', { name: 'Start' }))

    await waitFor(() => {
      expect(mockContents.setProcessBinding).toHaveBeenCalledWith(
        'vm/v86/test',
        'vm/v86',
        true,
      )
      expect(applyWorldOp).toHaveBeenCalled()
    })
    const [, opData] = applyWorldOp.mock.calls[0]
    const op = SetV86StateOp.fromBinary(opData)
    expect(op.objectKey).toBe('vm/v86/test')
    expect(op.state ?? VmState.VmState_STOPPED).toBe(VmState.VmState_RUNNING)
    expect(
      mockContents.setProcessBinding.mock.invocationCallOrder[0],
    ).toBeLessThan(applyWorldOp.mock.invocationCallOrder[0] ?? 0)
  })

  it('renders start operation errors without changing observed state', async () => {
    const { world, applyWorldOp } = buildWorld(
      VmV86.create({
        state: VmState.VmState_STOPPED,
        observedState: VmState.VmState_STOPPED,
      }),
    )
    applyWorldOp.mockRejectedValueOnce(new Error('state request failed'))

    render(
      <VmV86Viewer
        objectInfo={{
          info: {
            case: 'worldObjectInfo',
            value: { objectKey: 'vm/v86/test', objectType: 'vm/v86' },
          },
        }}
        worldState={{
          value: world,
          loading: false,
          error: null,
          retry: vi.fn(),
        }}
      />,
    )

    fireEvent.click(await screen.findByRole('button', { name: 'Start' }))
    expect(
      await screen.findByText(
        "Your change to the virtual machine didn't go through.",
      ),
    ).toBeDefined()
    expect(screen.getByText('state request failed')).toBeDefined()
    expect(screen.getAllByText('Stopped')).not.toHaveLength(0)
  })

  it('keeps start unavailable until process controls are ready', async () => {
    mockContentsResourceState.value = null
    const { world, applyWorldOp } = buildWorld(
      VmV86.create({
        state: VmState.VmState_STOPPED,
      }),
    )

    render(
      <VmV86Viewer
        objectInfo={{
          info: {
            case: 'worldObjectInfo',
            value: { objectKey: 'vm/v86/test', objectType: 'vm/v86' },
          },
        }}
        worldState={{
          value: world,
          loading: false,
          error: null,
          retry: vi.fn(),
        }}
      />,
    )

    const start = (await screen.findByRole('button', {
      name: 'Start',
    })) as HTMLButtonElement
    expect(start.disabled).toBe(true)
    fireEvent.click(start)
    expect(mockContents.setProcessBinding).not.toHaveBeenCalled()
    expect(applyWorldOp).not.toHaveBeenCalled()
  })
})
