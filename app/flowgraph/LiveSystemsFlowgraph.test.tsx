import { afterEach, describe, expect, it, vi } from 'vitest'
import { act, cleanup, fireEvent, render, screen } from '@testing-library/react'

import {
  FlowgraphEffectKind,
  FlowgraphPlacementKind,
  FlowgraphPortDirection,
  FlowgraphRunState,
  type FlowgraphRun,
  type FlowgraphSnapshot,
} from '@s4wave/sdk/flowgraph/flowgraph.pb.js'
import {
  pinRunEvidence,
  reopenPinnedEvidence,
} from '@s4wave/sdk/flowgraph/evidence.js'
import { StaleRevisionError } from '@s4wave/sdk/flowgraph/stale-revision-error.js'
import {
  BROKEN_CONNECTION_PREDICATE,
  PARAM_MANAGED_BY,
  PARAM_OWNER,
  readBrokenConnections,
  type BrokenConnectionRecord,
} from '@s4wave/sdk/flowgraph/ownership.js'
import type { IWorldState } from '@s4wave/sdk/world/world-state.js'
import { buildScriptStepNode } from '@s4wave/sdk/flowgraph/script.js'
import { traceFlowgraphNode } from '@s4wave/sdk/flowgraph/trace.js'
import { formatFlowgraphTracesTui } from '@s4wave/sdk/flowgraph/trace-tui.js'

vi.mock('@s4wave/web/hooks/useWorldQuery.js', () => ({
  useWorldQuery: () => ({
    value: [{ key: 'devices/host-a', label: 'host-a' }],
  }),
}))

import {
  reduceCameraAppBinding,
  resolveCameraEventRoute,
  type CameraAppBindingState,
} from '../camera/camera-app-binding.js'
import { buildGraph, cableId, connectProblem } from './flowgraphGraph.js'
import { parseFlowgraphPath } from './flowgraphPath.js'
import { buildTypedPairWizardEdit } from './flowgraph-wizard.js'
import {
  FlowgraphViewerBody,
  type FlowgraphRunsView,
} from './FlowgraphViewer.js'
import {
  useFlowgraphEditor,
  type FlowgraphEditor,
} from './useFlowgraphEditor.js'

afterEach(() => cleanup())

function makeEditor(overrides?: Partial<FlowgraphEditor>): FlowgraphEditor {
  return {
    busy: false,
    apply: vi.fn(async () => true),
    catalog: vi.fn(async () => ({ templates: [], presets: [] })),
    connect: vi.fn(async () => {}),
    disconnect: vi.fn(async () => {}),
    removeNode: vi.fn(async () => {}),
    confirmTrial: vi.fn(async () => {}),
    cancelRun: vi.fn(async () => {}),
    resumeRun: vi.fn(async () => {}),
    ...overrides,
  }
}

const emptyRuns: FlowgraphRunsView = {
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

const fakeWorld = { value: null, loading: false, error: null, retry: vi.fn() }

describe('Live Systems Flowgraph capabilities', () => {
  it('preserves pinned host, time, and revision with explicit missing-evidence gaps after service move and host disconnect', () => {
    const startedAt = new Date('2026-12-29T10:00:00.000Z')
    const run: FlowgraphRun = {
      flowgraphKey: 'flowgraph/svc',
      flowgraphRevision: 2n,
      standing: false,
      state: FlowgraphRunState.COMPLETE,
      startedAt,
      placements: {
        svc: {
          copies: [
            {
              kind: FlowgraphPlacementKind.DEVICE,
              objectKey: 'devices/host-a',
            },
          ],
        },
      },
      activations: [
        {
          nodeId: 'svc',
          taskKey: 'forge/task/1',
          done: true,
          output: 'ok',
          flowgraphRevision: 2n,
          attempt: 1,
        },
      ],
    }
    const pinned = pinRunEvidence('flowgraph-run/1', run, 'svc', 'forge/task/1')
    const movedSnapshot: FlowgraphSnapshot = {
      revision: 3n,
      state: { nodes: { svc: { typeId: 'tcp-port' } } },
      placements: {
        svc: {
          copies: [
            {
              kind: FlowgraphPlacementKind.DEVICE,
              objectKey: 'devices/host-b',
            },
          ],
        },
      },
    }
    const reopened = reopenPinnedEvidence(pinned, movedSnapshot, {
      hostExists: () => true,
      hostOnline: (k) => k === 'devices/host-b',
      taskExists: () => false,
    })

    render(
      <FlowgraphViewerBody
        flowgraphKey="flowgraph/svc"
        snapshot={movedSnapshot}
        graph={buildGraph(movedSnapshot)}
        status={null}
        editor={makeEditor()}
        runs={{ ...emptyRuns, run }}
        world={fakeWorld}
        target={{ kind: 'node', nodeId: 'svc' }}
        onNavigate={vi.fn()}
        reopenedEvidence={reopened}
      />,
    )

    expect(screen.getByText('Completed attempt')).toBeTruthy()
    expect(screen.getByText(/Recorded host: devices\/host-a/)).toBeTruthy()
    expect(screen.getByText(/Revision: 2/)).toBeTruthy()
    expect(screen.getByText(/2026-12-29T10:00:00.000Z/)).toBeTruthy()
    expect(
      screen.getByText(/Live service moved to devices\/host-b/),
    ).toBeTruthy()
    expect(screen.getByText(/Missing evidence \(host-offline\)/)).toBeTruthy()
    expect(
      screen.getByText(/Missing evidence \(live-logs-unavailable\)/),
    ).toBeTruthy()
  })

  it('shows managed ownership, broken monitor repair status, and stale-edit rejection alert', () => {
    const snapshot: FlowgraphSnapshot = {
      revision: 7n,
      state: {
        nodes: {
          'pod-v2': {
            typeId: 'workload/pod',
            parameters: {
              [PARAM_OWNER]: 'workload-controller',
              [PARAM_MANAGED_BY]: 'workload/pod',
            },
            ports: [
              {
                name: 'logs',
                direction: FlowgraphPortDirection.OUTPUT,
                typeId: 'stream',
              },
            ],
          },
          monitor: {
            typeId: 'tcp-port',
            reads: true,
            ports: [
              {
                name: 'in',
                direction: FlowgraphPortDirection.INPUT,
                typeId: 'stream',
              },
            ],
          },
        },
        connections: {},
      },
    }
    const broken: BrokenConnectionRecord[] = [
      {
        connectionId: 'watch-logs',
        outputNode: 'pod-v1',
        outputPort: 'logs',
        inputNode: 'monitor',
        inputPort: 'in',
        reason:
          'managed node pod-v1 was replaced; rebind monitor.in explicitly',
        previousOwner: 'workload-controller',
      },
    ]

    render(
      <FlowgraphViewerBody
        flowgraphKey="flowgraph/managed"
        snapshot={snapshot}
        graph={buildGraph(snapshot)}
        status={null}
        editor={makeEditor({
          staleConflict: {
            expectedRevision: 5n,
            currentRevision: 7n,
            current: snapshot,
          },
        })}
        runs={emptyRuns}
        world={fakeWorld}
        target={{ kind: 'node', nodeId: 'monitor' }}
        onNavigate={vi.fn()}
        brokenConnections={broken}
      />,
    )

    expect(
      screen.getByText(
        /Stale edit rejected: expected rev 5, current graph is at rev 7/,
      ),
    ).toBeTruthy()
    expect(
      screen.getByText(/Needs repair: managed node pod-v1 was replaced/),
    ).toBeTruthy()

    // Select the managed node: settings form and Remove node must be hidden.
    fireEvent.click(screen.getByRole('button', { name: 'Close inspector' }))
    render(
      <FlowgraphViewerBody
        flowgraphKey="flowgraph/managed"
        snapshot={snapshot}
        graph={buildGraph(snapshot)}
        status={null}
        editor={makeEditor()}
        runs={emptyRuns}
        world={fakeWorld}
        target={{ kind: 'node', nodeId: 'pod-v2' }}
        onNavigate={vi.fn()}
        brokenConnections={broken}
      />,
    )
    expect(
      screen.getAllByText(/workload-controller/).length,
    ).toBeGreaterThanOrEqual(1)
    expect(
      screen.queryByRole('button', { name: 'Remove node pod-v2' }),
    ).toBeNull()
  })

  it('maintains waiting-node trace parity across TS SDK, TUI formatter, and Web inspector', () => {
    const snapshot: FlowgraphSnapshot = {
      revision: 4n,
      state: {
        name: 'Waiting',
        nodes: {
          'wait-pod': {
            typeId: 'camera',
            objectKey: 'pods/default/wait',
            parameters: {
              [PARAM_OWNER]: 'workload-controller',
              [PARAM_MANAGED_BY]: 'workload/pod',
            },
          },
        },
      },
      placementStatuses: {
        'wait-pod': {
          waiting: 'No free Device has the labels gpu=true',
          copies: [],
        },
      },
    }

    const sdkTrace = traceFlowgraphNode(
      'flowgraph/wait',
      snapshot,
      'wait-pod',
      {
        canEdit: true,
        canReadLogs: true,
      },
    )
    expect(sdkTrace).not.toBeNull()
    expect(sdkTrace?.state).toBe('waiting')
    expect(sdkTrace?.firstMissingLink?.source).toBe('space-devices')
    expect(sdkTrace?.actions.find((a) => a.action === 'edit')?.deniedCode).toBe(
      403,
    )
    expect(
      sdkTrace?.actions.find((a) => a.action === 'read-logs')?.deniedCode,
    ).toBe(503)

    const tuiText = formatFlowgraphTracesTui([sdkTrace!])
    expect(tuiText).toContain('pods/default/wait')
    expect(tuiText).toContain('device @ space-devices')
    expect(tuiText).toContain('edit: denied (403)')
    expect(tuiText).toContain('read-logs: denied (503)')

    render(
      <FlowgraphViewerBody
        flowgraphKey="flowgraph/wait"
        snapshot={snapshot}
        graph={buildGraph(snapshot)}
        status={null}
        editor={makeEditor()}
        runs={emptyRuns}
        world={fakeWorld}
        target={{ kind: 'node', nodeId: 'wait-pod' }}
        onNavigate={vi.fn()}
      />,
    )
    expect(screen.getByText(/First missing link \(device @/)).toBeTruthy()
    expect(screen.getByText(/space-devices/)).toBeTruthy()
    expect(screen.getByText(/denied \(403\)/)).toBeTruthy()
    expect(screen.getAllByText(/denied \(503\)/).length).toBeGreaterThanOrEqual(
      1,
    )
  })

  it('keeps an old camera event pinned to its original node and port after replacing the detector in app binding', () => {
    let appState: CameraAppBindingState = {
      slots: {
        detector: {
          flowgraphKey: 'flowgraph/cam',
          nodeId: 'detector-v1',
          port: 'detections',
        },
      },
      events: [],
      selectedEventId: null,
    }
    appState = reduceCameraAppBinding(appState, {
      type: 'recordEvent',
      event: {
        eventId: 'ev-1',
        flowgraphKey: 'flowgraph/cam',
        flowgraphRevision: 2n,
        nodeId: 'detector-v1',
        port: 'detections',
      },
    })

    // Replace detector binding to detector-v2; old event route stays pinned to detector-v1.detections @ rev 2.
    appState = reduceCameraAppBinding(appState, {
      type: 'replaceSlot',
      slot: 'detector',
      target: {
        flowgraphKey: 'flowgraph/cam',
        nodeId: 'detector-v2',
        port: 'detections',
      },
    })
    const route = resolveCameraEventRoute(appState, 'ev-1')
    expect(route).toBe('flowgraph/cam/-/node/detector-v1/port/detections/rev/2')

    const parsed = parseFlowgraphPath(route!.split('/-/')[1]!)
    const replacedSnapshot: FlowgraphSnapshot = {
      revision: 5n,
      state: {
        nodes: {
          'detector-v2': {
            typeId: 'apriltag-detector',
            ports: [
              {
                name: 'detections',
                direction: FlowgraphPortDirection.OUTPUT,
                typeId: 'event',
              },
            ],
          },
        },
      },
    }

    render(
      <FlowgraphViewerBody
        flowgraphKey="flowgraph/cam"
        snapshot={replacedSnapshot}
        graph={buildGraph(replacedSnapshot)}
        status={null}
        editor={makeEditor()}
        runs={emptyRuns}
        world={fakeWorld}
        target={parsed}
        onNavigate={vi.fn()}
      />,
    )

    // Original node+port remains selected rather than silently jumping to detector-v2.
    expect(
      screen.getByRole('heading', { name: 'detector-v1.detections' }),
    ).toBeTruthy()
    expect(
      screen.getByText(/remains pinned to detector-v1\.detections \(rev 2\)/),
    ).toBeTruthy()
  })

  it('matches hand-wired typed ports with wizard output, rejects incompatible ports, and displays upfront cost and nested causal path', () => {
    const wizardEdit = buildTypedPairWizardEdit({
      sourceId: 'cam',
      sourceTypeId: 'camera',
      outputPort: 'video',
      targetId: 'det',
      targetTypeId: 'apriltag-detector',
      inputPort: 'frames',
      portTypeId: 'frame',
    })
    const expectedId = cableId(
      { nodeId: 'cam', port: 'video' },
      { nodeId: 'det', port: 'frames' },
    )
    expect(wizardEdit.setConnections?.[expectedId]).toEqual({
      outputNode: 'cam',
      outputPort: 'video',
      inputNode: 'det',
      inputPort: 'frames',
    })

    // Incompatible port types produce an explicit mismatch diagnostic naming both types.
    const incompatibleSnapshot: FlowgraphSnapshot = {
      revision: 1n,
      state: {
        nodes: {
          cam: {
            typeId: 'camera',
            ports: [
              {
                name: 'video',
                direction: FlowgraphPortDirection.OUTPUT,
                typeId: 'frame',
              },
            ],
          },
          summary: {
            typeId: 'step',
            ports: [
              {
                name: 'prompt',
                direction: FlowgraphPortDirection.INPUT,
                typeId: 'text',
              },
            ],
            step_presence: {
              case: 'step',
              value: {
                compositeFlowgraphKey: 'flowgraph/mid',
                bound: { maxSpend: 100n },
                effect: {
                  kinds: [
                    FlowgraphEffectKind.MODEL,
                    FlowgraphEffectKind.EXTERNAL,
                  ],
                  summary: 'Sends summary alert',
                },
              },
            },
          },
        },
      },
    }
    const graph = buildGraph(incompatibleSnapshot)
    const err = connectProblem(
      graph,
      { nodeId: 'cam', port: 'video' },
      { nodeId: 'summary', port: 'prompt' },
    )
    expect(err).toContain('type "frame"')
    expect(err).toContain('type "text"')

    const failedRun: FlowgraphRun = {
      flowgraphKey: 'flowgraph/root',
      flowgraphRevision: 1n,
      state: FlowgraphRunState.PAUSED,
      pausedNode: 'summary',
      pauseReason:
        'composite run paused at summary -> flowgraph/mid/inner -> flowgraph/inner/leaf: exit code 2',
    }
    render(
      <FlowgraphViewerBody
        flowgraphKey="flowgraph/root"
        snapshot={incompatibleSnapshot}
        graph={graph}
        status={null}
        editor={makeEditor()}
        runs={{
          ...emptyRuns,
          run: failedRun,
          pick: { kind: 'run', runKey: 'run/1' },
        }}
        world={fakeWorld}
        target={{ kind: 'node', nodeId: 'summary' }}
        onNavigate={vi.fn()}
      />,
    )
    expect(screen.getByText('Costs money')).toBeTruthy()
    expect(screen.getByText('Costs time')).toBeTruthy()
    expect(screen.getByText('External action')).toBeTruthy()
    expect(
      screen.getByText(
        /Causal path: composite run paused at summary -> flowgraph\/mid\/inner -> flowgraph\/inner\/leaf: exit code 2/,
      ),
    ).toBeTruthy()
  })

  it('compares script text logs and structured output, preserves labeled earlier attempts on failure, and opens Help from the failure', () => {
    const scriptNode = buildScriptStepNode({
      command: 'python3 check_frames.py',
      help: 'Checks dropped frames and writes JSON to result.',
      sampleArgs: '--gap 500ms clip.mp4',
    })
    const snapshot: FlowgraphSnapshot = {
      revision: 3n,
      state: { nodes: { check: scriptNode } },
    }
    const run: FlowgraphRun = {
      flowgraphKey: 'flowgraph/scripts',
      flowgraphRevision: 3n,
      state: FlowgraphRunState.PAUSED,
      pausedNode: 'check',
      pauseReason: 'exit status 2: clip missing',
      activations: [
        {
          nodeId: 'check',
          taskKey: 'task/1',
          done: true,
          output: 'result',
          flowgraphRevision: 2n,
          attempt: 1,
        },
        {
          nodeId: 'check',
          taskKey: 'task/2',
          done: true,
          output: '',
          flowgraphRevision: 3n,
          attempt: 2,
        },
      ],
    }

    render(
      <FlowgraphViewerBody
        flowgraphKey="flowgraph/scripts"
        snapshot={snapshot}
        graph={buildGraph(snapshot)}
        status={null}
        editor={makeEditor()}
        runs={{
          ...emptyRuns,
          run,
          pick: { kind: 'run', runKey: 'run/scripts' },
        }}
        world={fakeWorld}
        target={{ kind: 'node', nodeId: 'check' }}
        onNavigate={vi.fn()}
        attemptArtifacts={{
          'task/1': {
            textLog: 'scanned 120 frames',
            structuredText: '{"dropped":0}',
          },
          'task/2': {
            textLog: 'error: clip.mp4 not found',
            failureReason: 'exit status 2: clip missing',
          },
        }}
      />,
    )

    // Both labeled attempts stay visible, preserving Attempt #1's structured output.
    expect(
      screen.getAllByText('Attempt #1 (rev 2)').length,
    ).toBeGreaterThanOrEqual(1)
    expect(
      screen.getAllByText('Attempt #2 (rev 3)').length,
    ).toBeGreaterThanOrEqual(1)
    expect(screen.getByText('scanned 120 frames')).toBeTruthy()
    expect(screen.getByText('{"dropped":0}')).toBeTruthy()
    expect(screen.getByText('error: clip.mp4 not found')).toBeTruthy()

    // Open Help directly from the failure.
    fireEvent.click(screen.getByRole('button', { name: /Open Help/i }))
    expect(
      screen.getByRole('region', { name: 'Help: Script command' }),
    ).toBeTruthy()
    expect(
      screen.getByText('Checks dropped frames and writes JSON to result.'),
    ).toBeTruthy()
    expect(screen.getByText('--gap 500ms clip.mp4')).toBeTruthy()
  })

  it('editor.apply attaches expectedRevision, preserves explicit draft revisions, and reports staleConflict', async () => {
    const update = vi.fn().mockResolvedValue({})
    let currentEditor: FlowgraphEditor | null = null

    function Harness({ rev }: { rev: bigint }) {
      const editor = useFlowgraphEditor({ update } as never, rev)
      currentEditor = editor
      return (
        <div>
          {editor.staleConflict ? (
            <span role="alert">
              stale:{String(editor.staleConflict.expectedRevision)}/
              {String(editor.staleConflict.currentRevision)}
            </span>
          ) : null}
        </div>
      )
    }

    render(<Harness rev={7n} />)

    // Applying an add-node or preset edit without expectedRevision attaches revision 7n.
    await act(async () => {
      const ok = await currentEditor!.apply({
        setNodes: { added: { typeId: 'step' } },
      })
      expect(ok).toBe(true)
    })
    expect(update).toHaveBeenLastCalledWith({
      expectedRevision: 7n,
      setNodes: { added: { typeId: 'step' } },
    })

    // Caller-supplied expectedRevision (such as FlowgraphNodeSettings draft.revision) is preserved.
    await act(async () => {
      await currentEditor!.apply({
        expectedRevision: 5n,
        setNodes: { edited: { typeId: 'step' } },
      })
    })
    expect(update).toHaveBeenLastCalledWith({
      expectedRevision: 5n,
      setNodes: { edited: { typeId: 'step' } },
    })

    // A concurrent edit returning StaleRevisionError rejects the apply and sets staleConflict.
    update.mockRejectedValueOnce(
      new StaleRevisionError(7n, { revision: 9n, state: {} }),
    )
    await act(async () => {
      const ok = await currentEditor!.apply({
        setNodes: { conflicting: { typeId: 'step' } },
      })
      expect(ok).toBe(false)
    })
    expect(screen.getByRole('alert').textContent).toBe('stale:7/9')

    act(() => {
      currentEditor!.dismissStaleConflict?.()
    })
    expect(screen.queryByRole('alert')).toBeNull()
  })

  it('readBrokenConnections queries using the indexed broken-connection predicate', async () => {
    const label = JSON.stringify(
      [
        encodeURIComponent('cam.frame->pod.in'),
        'cam',
        'frame',
        'pod',
        'in',
        encodeURIComponent('managed node removed'),
        'workload-controller',
      ].join('&'),
    )
    const lookupGraphQuads = vi.fn().mockResolvedValue({
      quads: [{ predicate: BROKEN_CONNECTION_PREDICATE, label }],
    })
    const records = await readBrokenConnections(
      { lookupGraphQuads } as unknown as IWorldState,
      'flowgraph/main',
    )
    expect(lookupGraphQuads).toHaveBeenCalledWith(
      '<flowgraph/main>',
      BROKEN_CONNECTION_PREDICATE,
      undefined,
      undefined,
      500,
      undefined,
    )
    expect(records).toHaveLength(1)
    expect(records[0]?.connectionId).toBe('cam.frame->pod.in')
  })
})
