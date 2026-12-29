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
  toastError: vi.fn(),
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

vi.mock('@s4wave/web/hooks/useWorldQuery.js', () => ({
  useWorldQuery: () => ({ value: [] }),
}))

vi.mock('@s4wave/web/router/router-context.js', () => ({
  usePath: () => '/',
}))

vi.mock('@s4wave/web/ui/toast.js', () => ({
  toast: { error: h.toastError },
}))

vi.mock('@s4wave/web/contexts/space-container-context.js', () => ({
  SpaceContainerContext: {
    useContext: () => ({
      navigateToObjects: h.navigateToObjects,
    }),
  },
}))

import { FlowgraphInspector } from './FlowgraphInspector.js'
import { FlowgraphViewer } from './FlowgraphViewer.js'
import { buildGraph, connectProblem } from './flowgraphGraph.js'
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
      expectedRevision: 4n,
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
      expectedRevision: 4n,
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
      expectedRevision: 4n,
      removeConnectionIds: ['ops-to-design'],
    })
  })

  it('says why an input refuses a cable and keeps the output armed', () => {
    render(
      <FlowgraphViewer
        objectInfo={sampleObjectInfo}
        worldState={{} as never}
      />,
    )

    // design.in already has this cable.
    const reason =
      'Cannot join output ops.message of type "activation" to input design.in of type "activation": a cable already joins them'
    fireEvent.click(screen.getByLabelText('Draw a cable from ops.message'))
    fireEvent.click(screen.getByLabelText(reason))
    expect(h.toastError).toHaveBeenCalledWith(reason)
    expect(h.update).not.toHaveBeenCalled()
    expect(screen.getByLabelText('Connect to design.retry')).toBeTruthy()
  })
})

describe('flowgraph inspector', () => {
  afterEach(cleanup)

  it('says why a node is a draft and what its binding is missing', () => {
    const draft = 'no plugin loaded here supplies node type "test/late"'
    const detail = 'no plugin loaded here registers object type "test/thing"'
    const graph = buildGraph({
      ...sampleSnapshot,
      drafts: { ops: draft },
      bindings: {
        ops: {
          objectKey: 'thing/one',
          typeId: 'test/thing',
          state: FlowgraphBindingState.UNREGISTERED,
          ports: [],
          detail,
        },
      },
    })
    render(
      <FlowgraphInspector
        graph={graph}
        revision={4n}
        world={{} as never}
        selection={{ kind: 'node', nodeId: 'ops' }}
        editor={{} as never}
        runKey={null}
        values={null}
        nodeRuns={null}
        onNavigate={vi.fn()}
        onSelect={vi.fn()}
      />,
    )
    expect(screen.getByText('Draft, cannot run here')).toBeTruthy()
    expect(screen.getByText(draft)).toBeTruthy()
    expect(screen.getByText('Unregistered type')).toBeTruthy()
    expect(screen.getByText(detail)).toBeTruthy()
    // Its placement stays listed.
    expect(screen.getByText('Placed on')).toBeTruthy()
  })
})

describe('flowgraph graph', () => {
  it('marks a draft node with its reason and keeps its other rows', () => {
    const reason = 'no plugin loaded here supplies node type "test/late"'
    const graph = buildGraph({ ...sampleSnapshot, drafts: { ops: reason } })
    const plain = buildGraph(sampleSnapshot)
    expect(graph.byId.get('ops')!.draft).toBe(reason)
    expect(graph.byId.get('ops')!.rows).toEqual([
      { kind: 'draft', reason },
      ...plain.byId.get('ops')!.rows,
    ])
    expect(graph.byId.get('design')!.draft).toBe('')
  })

  it('names both ports and their types in a refused cable', () => {
    const typed: FlowgraphSnapshot = {
      ...sampleSnapshot,
      state: {
        ...sampleSnapshot.state!,
        nodes: {
          ...sampleSnapshot.state!.nodes,
          tcp: {
            typeId: 'tcp-port',
            ports: [
              {
                name: 'stream',
                direction: FlowgraphPortDirection.OUTPUT,
                typeId: 'stream',
              },
            ],
          },
        },
      },
    }
    expect(
      connectProblem(
        buildGraph(typed),
        { nodeId: 'tcp', port: 'stream' },
        { nodeId: 'design', port: 'in' },
      ),
    ).toBe(
      'Cannot join output tcp.stream of type "stream" to input design.in of type "activation": the port types differ',
    )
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
    expect(
      connectProblem(graph, from, { nodeId: 'design', port: 'retry' }),
    ).toBeNull()
    expect(
      connectProblem(graph, from, { nodeId: 'design', port: 'in' }),
    ).toContain('a cable already joins them')
    expect(
      connectProblem(graph, from, { nodeId: 'ops', port: 'message' }),
    ).toContain('ops.message (no such port)')
  })
})
