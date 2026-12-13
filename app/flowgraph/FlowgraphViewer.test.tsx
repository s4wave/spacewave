import { afterEach, describe, expect, it, vi } from 'vitest'
import {
  act,
  cleanup,
  fireEvent,
  render,
  screen,
  within,
} from '@testing-library/react'

import {
  FlowgraphBindingState,
  FlowgraphPlacementKind,
  FlowgraphPortDirection,
  type FlowgraphSnapshot,
} from '@s4wave/sdk/flowgraph/flowgraph.pb.js'

const h = vi.hoisted(() => ({
  update: vi.fn().mockResolvedValue({}),
  navigateToObjects: vi.fn(),
  streamRetry: vi.fn(),
}))

const sampleSnapshot: FlowgraphSnapshot = {
  revision: 4n,
  state: {
    name: 'GLaDOS Space',
    trial: {
      trialId: 'trial-4',
      acceptedRevision: 3n,
      deadlineUnixSeconds: 1900000000n,
      confirmed: false,
    },
    nodes: {
      ops: {
        typeId: 'flowgraph/event-source',
        objectKey: 'glados/matrix-rooms/ops',
        reads: false,
        parameters: {},
        ports: [
          {
            name: 'message',
            direction: FlowgraphPortDirection.OUTPUT,
            typeId: 'activation',
            condition: '',
          },
        ],
      },
      design: {
        typeId: 'step',
        objectKey: '',
        reads: false,
        parameters: {},
        ports: [
          {
            name: 'in',
            direction: FlowgraphPortDirection.INPUT,
            typeId: 'activation',
            condition: '',
          },
          {
            name: 'retry',
            direction: FlowgraphPortDirection.INPUT,
            typeId: 'activation',
            condition: '',
          },
          {
            name: 'done',
            direction: FlowgraphPortDirection.OUTPUT,
            typeId: 'activation',
            condition: '',
          },
        ],
        step_presence: {
          case: 'step',
          value: {
            prompt: '',
            skills: [],
            keyed: true,
            failurePort: '',
            compositeFlowgraphKey: 'flowgraph/design-composite',
          },
        },
      },
    },
    connections: {
      'ops-to-design': {
        outputNode: 'ops',
        outputPort: 'message',
        inputNode: 'design',
        inputPort: 'in',
      },
    },
  },
  placements: {
    ops: {
      copies: [
        {
          kind: FlowgraphPlacementKind.DEVICE,
          objectKey: 'device/thumper',
        },
      ],
    },
  },
  bindings: {
    ops: {
      objectKey: 'glados/matrix-rooms/ops',
      typeId: '',
      state: FlowgraphBindingState.UNAVAILABLE,
      ports: [],
    },
  },
}

vi.mock('@s4wave/web/hooks/useAccessTypedHandle.js', () => ({
  useAccessTypedHandle: () => ({
    value: {
      watch: vi.fn(),
      update: h.update,
    },
    loading: false,
    error: null,
    retry: vi.fn(),
  }),
}))

vi.mock('@aptre/bldr-sdk/hooks/useStreamingResource.js', () => ({
  useStreamingResource: () => ({
    value: sampleSnapshot,
    loading: false,
    error: null,
    retry: h.streamRetry,
  }),
}))

vi.mock('@s4wave/web/contexts/space-container-context.js', () => ({
  SpaceContainerContext: {
    useContext: () => ({
      navigateToObjects: h.navigateToObjects,
    }),
  },
}))

import { FlowgraphViewer } from './FlowgraphViewer.js'
import { buildGraph, canConnect } from './flowgraphGraph.js'
import { layoutGraph } from './flowgraphLayout.js'

const sampleObjectInfo = {
  info: {
    case: 'worldObjectInfo' as const,
    value: {
      objectKey: 'flowgraph/glados',
      objectType: 'flowgraph',
    },
  },
}

describe('FlowgraphViewer', () => {
  afterEach(() => {
    cleanup()
    vi.clearAllMocks()
  })

  it('renders nodes, unavailable bindings, composite drill-down, and trial confirmation', () => {
    render(
      <FlowgraphViewer
        objectInfo={sampleObjectInfo}
        worldState={{} as never}
      />,
    )

    expect(screen.getByText('GLaDOS Space')).toBeTruthy()
    expect(
      screen.getByRole('group', { name: 'ops, Event source' }),
    ).toBeTruthy()
    expect(screen.getByText('Unavailable')).toBeTruthy()
    // Placement shows the device's short name, not its full key.
    expect(screen.getByText('thumper')).toBeTruthy()

    // Selecting the composite node opens the inspector, whose subgraph
    // link drills down to the child Flowgraph.
    fireEvent.click(screen.getByRole('button', { name: 'design' }))
    const inspector = screen.getByRole('complementary', { name: 'Inspector' })
    fireEvent.click(within(inspector).getByText('flowgraph/design-composite'))
    expect(h.navigateToObjects).toHaveBeenCalledWith([
      'flowgraph/design-composite',
    ])

    // Confirming the trial writes setTrial with confirmed: true.
    const banner = screen
      .getByText(/Trial trial-4 pending/)
      .closest('[role="status"]') as HTMLElement
    expect(within(banner).getByText(/rev 3/)).toBeTruthy()
    fireEvent.click(
      within(banner).getByRole('button', { name: 'Confirm trial' }),
    )
    expect(h.update).toHaveBeenCalledWith({
      setTrial: expect.objectContaining({
        trialId: 'trial-4',
        confirmed: true,
      }),
    })
  })

  it('wires a new cable between ports and disconnects an existing cable', async () => {
    render(
      <FlowgraphViewer
        objectInfo={sampleObjectInfo}
        worldState={{} as never}
      />,
    )

    // Arm ops.message, then click the free design.retry input. The input
    // already wired from ops.message does not take a duplicate cable.
    fireEvent.click(screen.getByLabelText('Draw a cable from ops.message'))
    expect(screen.queryByLabelText('Connect to design.in')).toBeNull()
    await act(async () => {
      fireEvent.click(screen.getByLabelText('Connect to design.retry'))
    })
    expect(h.update).toHaveBeenCalledWith({
      setConnections: {
        'ops.message->design.retry': {
          outputNode: 'ops',
          outputPort: 'message',
          inputNode: 'design',
          inputPort: 'retry',
        },
      },
    })

    // Select the existing cable and disconnect it from the inspector.
    fireEvent.click(
      screen.getByRole('button', { name: 'Cable ops.message to design.in' }),
    )
    await act(async () => {
      fireEvent.click(screen.getByLabelText('Disconnect ops-to-design'))
    })
    expect(h.update).toHaveBeenCalledWith({
      removeConnectionIds: ['ops-to-design'],
    })
  })
})

describe('flowgraph layout', () => {
  it('places each node right of the nodes that feed it', () => {
    const at = layoutGraph(buildGraph(sampleSnapshot))
    expect(at.get('ops')!.x).toBeLessThan(at.get('design')!.x)
  })

  it('lays out a cycle without looping', () => {
    const cyclic: FlowgraphSnapshot = {
      ...sampleSnapshot,
      state: {
        ...sampleSnapshot.state!,
        connections: {
          ...sampleSnapshot.state!.connections,
          back: {
            outputNode: 'design',
            outputPort: 'done',
            inputNode: 'design',
            inputPort: 'retry',
          },
        },
      },
    }
    const at = layoutGraph(buildGraph(cyclic))
    expect(at.size).toBe(2)
  })

  it('accepts a cable only between free ports of the same type', () => {
    const graph = buildGraph(sampleSnapshot)
    const from = { nodeId: 'ops', port: 'message' }
    expect(canConnect(graph, from, { nodeId: 'design', port: 'retry' })).toBe(
      true,
    )
    expect(canConnect(graph, from, { nodeId: 'design', port: 'in' })).toBe(
      false,
    )
    expect(canConnect(graph, from, { nodeId: 'ops', port: 'message' })).toBe(
      false,
    )
  })
})
