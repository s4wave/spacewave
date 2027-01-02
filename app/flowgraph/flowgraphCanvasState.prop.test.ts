import * as fc from 'fast-check'
import type { Command } from 'fast-check'
import { describe, expect, it } from 'vitest'

import { FlowgraphNode } from '@s4wave/sdk/flowgraph/flowgraph.pb.js'
import {
  OutcomeTracker,
  runSyncModelProperty,
} from '@s4wave/web/test/state-machine.js'

import {
  initialCanvasState,
  liveSelection,
  liveWiring,
  reduceCanvas,
  type CanvasEvent,
  type CanvasState,
  type Selection,
} from './flowgraphCanvasState.js'
import type { FlowgraphGraph, GraphCable, GraphNode } from './flowgraphGraph.js'
import type { Point } from './flowgraphLayout.js'

// Stateful fast-check property suite for the flowgraph patch-bay canvas state
// machine. Exercises selection, wiring, pointer tracking, cancellation, node
// drag overrides, layout reset, and live graph removals against a reference
// model.

const NODE_IDS = ['n0', 'n1', 'n2', 'n3'] as const
const PORT_NAMES = ['outA', 'outB'] as const
const CABLE_IDS = ['c0', 'c1', 'c2'] as const

interface CanvasModel {
  selection: Selection
  wiringNode: string | null
  wiringPort: string | null
  wiringPointer: Point | null
  moved: Map<string, Point>
  presentNodes: Set<string>
  presentCables: Set<string>
  missingPorts: Set<string>
}

interface CanvasReal {
  state: CanvasState
}

function makeGraph(model: CanvasModel): FlowgraphGraph {
  const nodes: GraphNode[] = []
  const byId = new Map<string, GraphNode>()
  for (const id of model.presentNodes) {
    const node: GraphNode = {
      id,
      node: FlowgraphNode.create(),
      kind: 'step',
      kindLabel: 'step',
      inputs: [],
      outputs: PORT_NAMES.map((name) => ({
        name,
        typeId: 'text/plain',
        condition: '',
        missing: model.missingPorts.has(`${id}:${name}`),
      })),
      rows: [],
      binding: null,
      copies: [],
      status: null,
      draft: '',
    }
    nodes.push(node)
    byId.set(id, node)
  }
  const cables: GraphCable[] = [...model.presentCables].map((id) => ({
    id,
    from: { nodeId: 'n0', port: 'outA' },
    to: { nodeId: 'n1', port: 'inA' },
    typeId: 'text/plain',
  }))
  return { nodes, byId, cables }
}

function assertMatches(model: CanvasModel, state: CanvasState, op: string) {
  expect(state.selection, `${op}: selection`).toEqual(model.selection)
  if (model.wiringNode === null) {
    expect(state.wiring.kind, `${op}: wiring idle`).toBe('idle')
  } else {
    expect(state.wiring.kind, `${op}: wiring active`).toBe('wiring')
    if (state.wiring.kind === 'wiring') {
      expect(state.wiring.from.nodeId, `${op}: wiring node`).toBe(
        model.wiringNode,
      )
      expect(state.wiring.from.port, `${op}: wiring port`).toBe(
        model.wiringPort,
      )
      expect(state.wiring.pointer, `${op}: wiring pointer`).toEqual(
        model.wiringPointer,
      )
    }
  }
  expect(
    Object.fromEntries([...state.moved].sort(([a], [b]) => a.localeCompare(b))),
    `${op}: moved map`,
  ).toEqual(
    Object.fromEntries([...model.moved].sort(([a], [b]) => a.localeCompare(b))),
  )

  // Verify live projection invariants against concurrent graph changes.
  const graph = makeGraph(model)
  const projectedSel = liveSelection(state.selection, graph)
  if (projectedSel.kind === 'node') {
    expect(model.presentNodes.has(projectedSel.nodeId)).toBe(true)
  } else if (projectedSel.kind === 'cable') {
    expect(model.presentCables.has(projectedSel.cableId)).toBe(true)
  }

  const projectedWire = liveWiring(state.wiring, graph)
  if (projectedWire.kind === 'wiring') {
    expect(model.presentNodes.has(projectedWire.from.nodeId)).toBe(true)
    expect(
      model.missingPorts.has(
        `${projectedWire.from.nodeId}:${projectedWire.from.port}`,
      ),
    ).toBe(false)
  }
}

class CanvasEventCommand implements Command<CanvasModel, CanvasReal> {
  constructor(
    private readonly event: CanvasEvent,
    private readonly tracker: OutcomeTracker,
  ) {}

  check(): boolean {
    return true
  }

  run(model: CanvasModel, real: CanvasReal): void {
    const prev = real.state
    const next = reduceCanvas(prev, this.event)
    real.state = next
    this.tracker.record(this.event.kind)

    switch (this.event.kind) {
      case 'select':
        model.selection = this.event.selection
        model.wiringNode = null
        model.wiringPort = null
        model.wiringPointer = null
        break
      case 'startWiring':
        model.wiringNode = this.event.from.nodeId
        model.wiringPort = this.event.from.port
        model.wiringPointer = this.event.pointer
        break
      case 'pointer':
        if (model.wiringNode !== null) {
          model.wiringPointer = this.event.point
        }
        break
      case 'cancel':
        if (model.wiringNode !== null) {
          model.wiringNode = null
          model.wiringPort = null
          model.wiringPointer = null
        } else {
          model.selection = { kind: 'none' }
        }
        break
      case 'moveNode':
        model.moved.set(this.event.nodeId, this.event.position)
        break
      case 'resetLayout':
        model.moved.clear()
        break
    }

    assertMatches(model, next, this.toString())
  }

  toString(): string {
    return JSON.stringify(this.event)
  }
}

class GraphMutateCommand implements Command<CanvasModel, CanvasReal> {
  constructor(
    private readonly kind: 'toggleNode' | 'toggleCable' | 'togglePortMissing',
    private readonly target: string,
    private readonly tracker: OutcomeTracker,
  ) {}

  check(): boolean {
    return true
  }

  run(model: CanvasModel, real: CanvasReal): void {
    this.tracker.record(this.kind)
    if (this.kind === 'toggleNode') {
      if (model.presentNodes.has(this.target)) {
        model.presentNodes.delete(this.target)
      } else {
        model.presentNodes.add(this.target)
      }
    } else if (this.kind === 'toggleCable') {
      if (model.presentCables.has(this.target)) {
        model.presentCables.delete(this.target)
      } else {
        model.presentCables.add(this.target)
      }
    } else if (model.missingPorts.has(this.target)) {
      model.missingPorts.delete(this.target)
    } else {
      model.missingPorts.add(this.target)
    }
    assertMatches(model, real.state, this.toString())
  }

  toString(): string {
    return `${this.kind}(${this.target})`
  }
}

function buildCanvasCommands(
  tracker: OutcomeTracker,
): fc.Arbitrary<Command<CanvasModel, CanvasReal>>[] {
  const arbNode = fc.constantFrom(...NODE_IDS)
  const arbPort = fc.constantFrom(...PORT_NAMES)
  const arbCable = fc.constantFrom(...CABLE_IDS)
  const arbPoint: fc.Arbitrary<Point> = fc.record({
    x: fc.integer({ min: -500, max: 500 }),
    y: fc.integer({ min: -500, max: 500 }),
  })
  const arbSelection: fc.Arbitrary<Selection> = fc.oneof(
    fc.constant({ kind: 'none' as const }),
    arbNode.map((nodeId) => ({ kind: 'node' as const, nodeId })),
    arbCable.map((cableId) => ({ kind: 'cable' as const, cableId })),
  )

  return [
    arbSelection.map(
      (selection) =>
        new CanvasEventCommand({ kind: 'select', selection }, tracker),
    ),
    fc
      .record({
        nodeId: arbNode,
        port: arbPort,
        pointer: fc.option(arbPoint, { nil: null }),
      })
      .map(
        ({ nodeId, port, pointer }) =>
          new CanvasEventCommand(
            {
              kind: 'startWiring',
              from: { nodeId, port },
              typeId: 'text/plain',
              pointer,
            },
            tracker,
          ),
      ),
    arbPoint.map(
      (point) => new CanvasEventCommand({ kind: 'pointer', point }, tracker),
    ),
    fc.constant(new CanvasEventCommand({ kind: 'cancel' }, tracker)),
    fc
      .record({ nodeId: arbNode, position: arbPoint })
      .map(
        ({ nodeId, position }) =>
          new CanvasEventCommand(
            { kind: 'moveNode', nodeId, position },
            tracker,
          ),
      ),
    fc.constant(new CanvasEventCommand({ kind: 'resetLayout' }, tracker)),
    arbNode.map((id) => new GraphMutateCommand('toggleNode', id, tracker)),
    arbCable.map((id) => new GraphMutateCommand('toggleCable', id, tracker)),
    fc
      .tuple(arbNode, arbPort)
      .map(
        ([nodeId, port]) =>
          new GraphMutateCommand(
            'togglePortMissing',
            `${nodeId}:${port}`,
            tracker,
          ),
      ),
  ]
}

describe('reduceCanvas stateful properties', () => {
  it('agrees with model and drops vanished graph targets in live projections', async () => {
    const tracker = new OutcomeTracker()
    await runSyncModelProperty<CanvasModel, CanvasReal>({
      commands: buildCanvasCommands(tracker),
      options: { numRuns: 250, maxCommands: 45 },
      setup: () => ({
        model: {
          selection: { kind: 'none' },
          wiringNode: null,
          wiringPort: null,
          wiringPointer: null,
          moved: new Map(),
          presentNodes: new Set(NODE_IDS),
          presentCables: new Set(CABLE_IDS),
          missingPorts: new Set(),
        },
        real: { state: initialCanvasState },
      }),
    })
    expect(tracker.count('select')).toBeGreaterThan(0)
    expect(tracker.count('startWiring')).toBeGreaterThan(0)
    expect(tracker.count('cancel')).toBeGreaterThan(0)
    expect(tracker.count('toggleNode')).toBeGreaterThan(0)
  })
})
