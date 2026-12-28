import { afterEach, describe, expect, it, vi } from 'vitest'
import {
  act,
  cleanup,
  fireEvent,
  render,
  screen,
  waitFor,
} from '@testing-library/react'

import { DeviceCapabilityState } from '@s4wave/sdk/device/device.pb.js'
import {
  FlowgraphPlacementKind,
  FlowgraphRunState,
  FlowgraphValueState,
  type FlowgraphSnapshot,
  type UpdateFlowgraphRequest,
  type WatchFlowgraphValueResponse,
} from '@s4wave/sdk/flowgraph/flowgraph.pb.js'

vi.mock('@s4wave/web/hooks/useWorldQuery.js', () => ({
  useWorldQuery: () => ({ value: [{ key: 'devices/a', label: 'laptop' }] }),
}))

import {
  FlowgraphViewerBody,
  type FlowgraphRunsView,
} from './FlowgraphViewer.js'
import { newNodeId, parsePairs } from './flowgraphNodeEdit.js'
import { buildGraph } from './flowgraphGraph.js'
import { parseFlowgraphPath, type FlowgraphTarget } from './flowgraphPath.js'
import type { FlowgraphEditor } from './useFlowgraphEditor.js'

const preset: UpdateFlowgraphRequest = { setNodes: { files: {} } }

// editorWith is an editor whose edits all land, recorded by apply.
function editorWith(apply: FlowgraphEditor['apply']): FlowgraphEditor {
  return {
    busy: false,
    apply,
    catalog: async () => ({
      templates: [
        {
          name: 'Read file',
          node: { typeId: 'step', step_presence: { case: 'step', value: {} } },
        },
        { name: 'TCP port', node: { typeId: 'tcp-port' } },
      ],
      presets: [{ id: 'latest', name: 'Keep the latest file', edit: preset }],
    }),
    connect: vi.fn(),
    disconnect: vi.fn(),
    removeNode: vi.fn(),
    confirmTrial: vi.fn(),
    cancelRun: vi.fn(),
    resumeRun: vi.fn(),
  }
}

const noRuns: FlowgraphRunsView = {
  values: null,
  list: { runs: [], total: 0 },
  error: null,
  retry: vi.fn(),
  pick: { kind: 'latest' },
  onPick: vi.fn(),
  run: null,
  runError: null,
  runRetry: vi.fn(),
}

// show renders the workbench for a snapshot.
function show(
  snapshot: FlowgraphSnapshot,
  apply: FlowgraphEditor['apply'],
  runs = noRuns,
  target: FlowgraphTarget = { kind: 'graph' },
  onNavigate = vi.fn(),
) {
  render(
    <FlowgraphViewerBody
      flowgraphKey="flowgraph/main"
      snapshot={snapshot}
      graph={buildGraph(snapshot)}
      status={null}
      editor={editorWith(apply)}
      runs={runs}
      world={{ value: null, loading: false, error: null, retry: vi.fn() }}
      target={target}
      onNavigate={onNavigate}
    />,
  )
}

const activation = (name: string, direction: number) => ({
  name,
  direction,
  typeId: 'activation',
})

// joined is a graph of a Step a that feeds a composite Step b.
const joined: FlowgraphSnapshot = {
  revision: 5n,
  state: {
    nodes: {
      a: {
        typeId: 'step',
        objectKey: 'fs/in',
        parameters: { glob: '*.txt' },
        ports: [activation('out', 2)],
        step_presence: { case: 'step', value: {} },
      },
      b: {
        typeId: 'step',
        ports: [activation('in', 1)],
        step_presence: {
          case: 'step',
          value: { compositeFlowgraphKey: 'flowgraph/inner' },
        },
      },
    },
    connections: {
      c1: {
        outputNode: 'a',
        outputPort: 'out',
        inputNode: 'b',
        inputPort: 'in',
      },
    },
  },
}

// stopped is a view of a run whose composite Step b stopped.
const stopped: FlowgraphRunsView = {
  ...noRuns,
  pick: { kind: 'run', runKey: 'run/1' },
  run: {
    state: FlowgraphRunState.PAUSED,
    pausedNode: 'b',
    pauseReason: 'composite run paused: boom',
    activations: [{ nodeId: 'b', done: true, childRunKey: 'run/1/child/c1' }],
  },
}

afterEach(cleanup)

describe('starting a Flowgraph', () => {
  it('starts from a preset or a node with the same kind of edit', async () => {
    const apply = vi.fn().mockResolvedValue(true)
    show({ revision: 1n, state: {} }, apply)
    fireEvent.click(await screen.findByText('Keep the latest file'))
    expect(apply).toHaveBeenLastCalledWith(preset)

    fireEvent.click(screen.getByText('Add a node'))
    fireEvent.click(await screen.findByText('TCP port'))
    await waitFor(() =>
      expect(apply).toHaveBeenLastCalledWith({
        setNodes: { 'tcp-port': { typeId: 'tcp-port' } },
      }),
    )
  })

  it('names an added node after its template without a clash', () => {
    const graph = buildGraph({ state: { nodes: { 'tcp-port': {} } } })
    expect(newNodeId('TCP port', graph)).toBe('tcp-port-2')
    expect(newNodeId('Read file', graph)).toBe('read-file')
  })
})

describe('node settings', () => {
  it('saves the object, Device and parameters as one edit of the read revision', async () => {
    const apply = vi.fn().mockResolvedValue(true)
    show(joined, apply)
    fireEvent.click(screen.getByRole('button', { name: 'a' }))
    expect(screen.queryByText('Save')).toBeNull()
    fireEvent.change(screen.getByLabelText('Object'), {
      target: { value: 'fs/other' },
    })
    fireEvent.change(screen.getByLabelText('Device'), {
      target: { value: 'devices/a' },
    })
    await act(async () => {
      fireEvent.click(screen.getByText('Save'))
    })
    expect(apply).toHaveBeenCalledWith({
      expectedRevision: 5n,
      setNodes: {
        a: { ...joined.state!.nodes!.a, objectKey: 'fs/other' },
      },
      setPlacements: {
        a: {
          copies: [
            { kind: FlowgraphPlacementKind.DEVICE, objectKey: 'devices/a' },
          ],
        },
      },
    })
  })

  it('sets the labels a service needs and the graph a Step runs', async () => {
    const apply = vi.fn().mockResolvedValue(true)
    const step = { case: 'step' as const, value: {} }
    show(
      {
        revision: 2n,
        state: {
          nodes: {
            cam: { typeId: 'camera' },
            sub: { typeId: 'step', step_presence: step },
          },
        },
      },
      apply,
    )
    fireEvent.click(screen.getByRole('button', { name: 'cam' }))
    fireEvent.change(screen.getByLabelText('Needs labels'), {
      target: { value: 'gpu=true' },
    })
    await act(async () => {
      fireEvent.click(screen.getByText('Save'))
    })
    expect(apply.mock.lastCall?.[0].setNodes.cam.requirements_presence).toEqual(
      { case: 'requirements', value: { matchLabels: { gpu: 'true' } } },
    )

    fireEvent.click(screen.getByRole('button', { name: 'sub' }))
    expect(screen.queryByLabelText('Needs labels')).toBeNull()
    fireEvent.change(screen.getByLabelText('Subgraph'), {
      target: { value: 'flowgraph/inner' },
    })
    await act(async () => {
      fireEvent.click(screen.getByText('Save'))
    })
    expect(apply.mock.lastCall?.[0].setNodes.sub.step_presence).toEqual({
      case: 'step',
      value: { compositeFlowgraphKey: 'flowgraph/inner' },
    })
  })

  it('refuses a parameter line without a name', () => {
    expect(parsePairs('a=1\n b = x=y ')).toEqual({
      pairs: { a: '1', b: 'x=y' },
    })
    expect(parsePairs('nonsense')).toHaveProperty('error')
  })
})

describe('placement status', () => {
  it('shows why a Device refused a node and what a waiting node needs', () => {
    const refusal = 'node type "camera" is not allowed by the Device policy'
    const waiting = 'No free Device has the labels gpu=true'
    show(
      {
        revision: 1n,
        state: {
          nodes: {
            named: { typeId: 'camera' },
            needs: {
              typeId: 'camera',
              requirements_presence: {
                case: 'requirements',
                value: { matchLabels: { gpu: 'true' } },
              },
            },
          },
        },
        placements: {
          named: {
            copies: [
              { kind: FlowgraphPlacementKind.DEVICE, objectKey: 'devices/a' },
            ],
          },
        },
        placementStatuses: {
          named: {
            copies: [
              {
                deviceKey: 'devices/a',
                state: DeviceCapabilityState.REJECTED,
                detail: refusal,
              },
            ],
          },
          needs: { waiting },
        },
      },
      vi.fn(),
    )
    expect(screen.getByText('Refused')).toBeTruthy()
    expect(screen.getByText(waiting)).toBeTruthy()
    fireEvent.click(screen.getByRole('button', { name: 'named' }))
    expect(screen.getByText(refusal)).toBeTruthy()
  })
})

describe('links into a Flowgraph', () => {
  it('reads the node or run a path names', () => {
    expect(parseFlowgraphPath('/')).toEqual({ kind: 'graph' })
    expect(parseFlowgraphPath('/node/src')).toEqual({
      kind: 'node',
      nodeId: 'src',
    })
    expect(parseFlowgraphPath('/run/run/1/child/c1')).toEqual({
      kind: 'run',
      runKey: 'run/1/child/c1',
    })
  })

  it('opens a stopped run at its Step and follows it into the subgraph', () => {
    const onNavigate = vi.fn()
    show(joined, vi.fn(), stopped, { kind: 'run', runKey: 'run/1' }, onNavigate)
    // The Step that stopped is selected without a press.
    expect(screen.getByRole('heading', { name: 'b' })).toBeTruthy()
    fireEvent.click(screen.getByTitle('Open run/1/child/c1'))
    expect(onNavigate).toHaveBeenCalledWith([
      'flowgraph/inner/-/run/run/1/child/c1',
    ])
  })
})

describe('cable values', () => {
  // values follows one value, or a refusal.
  const valuesOf = (value: WatchFlowgraphValueResponse | Error) => ({
    watchTrack: vi.fn(),
    async *watchValue() {
      if (value instanceof Error) throw value
      yield value
    },
  })

  it('shows the newest value on the selected cable', async () => {
    const values = valuesOf({
      state: FlowgraphValueState.WAITING,
      key: 'a.txt',
      data: true,
      size: 5n,
      preview: new TextEncoder().encode('hello'),
    })
    show(joined, vi.fn(), { ...stopped, values })
    fireEvent.click(screen.getByRole('button', { name: 'Cable a.out to b.in' }))
    expect(
      await screen.findByText('Waiting at the input, key a.txt'),
    ).toBeTruthy()
    expect(screen.getByText('hello')).toBeTruthy()
  })

  it('shows neither a value nor its size to a refused viewer', async () => {
    show(joined, vi.fn(), { ...stopped, values: valuesOf(new Error('denied')) })
    fireEvent.click(screen.getByRole('button', { name: 'Cable a.out to b.in' }))
    expect((await screen.findByRole('alert')).textContent).toBe(
      'Could not read the value: denied',
    )
    expect(screen.queryByLabelText('Value preview')).toBeNull()
    expect(screen.queryByText(/\d B/)).toBeNull()
  })
})
