import type { ViewerStatusProps } from '@s4wave/web/object/viewer-status.js'
import {
  FlowgraphBindingState,
  FlowgraphPortDirection,
  type FlowgraphNode,
  type FlowgraphPort,
  type FlowgraphSnapshot,
} from '@s4wave/sdk/flowgraph/flowgraph.pb.js'

import {
  RUN_FIXTURES,
  noRuns,
  type FlowgraphRunsFixture,
} from './run-fixtures.js'

// port declares one authored port.
function port(
  name: string,
  direction: 'in' | 'out',
  typeId = 'activation',
): FlowgraphPort {
  return {
    name,
    direction:
      direction === 'in'
        ? FlowgraphPortDirection.INPUT
        : FlowgraphPortDirection.OUTPUT,
    typeId,
    condition: '',
  }
}

// step declares a Step node with the given ports and prompt.
function step(ports: FlowgraphPort[], prompt: string): FlowgraphNode {
  return {
    typeId: 'step',
    objectKey: '',
    reads: false,
    parameters: {},
    ports,
    step_presence: {
      case: 'step',
      value: { prompt, skills: [], keyed: false, failurePort: '' },
    },
  }
}

// cable declares a connection under the editor's connection ID.
function cable(from: string, to: string) {
  const [outputNode, outputPort] = from.split('.')
  const [inputNode, inputPort] = to.split('.')
  return [
    `${from}->${to}`,
    { outputNode, outputPort, inputNode, inputPort },
  ] as const
}

/**
 * docPipeline is the document pipeline in the operator's screenshot: a UnixFS
 * event source feeds four Steps that extract, title, summarize and render a
 * document, and an object sink stores the HTML. Demonstration data.
 */
export function docPipeline(): FlowgraphSnapshot {
  return {
    revision: 2n,
    state: {
      name: 'UnixFS Document to Summary and HTML',
      nodes: {
        source: {
          typeId: 'flowgraph/event-source',
          objectKey: 'doc-pipeline-test-in',
          reads: false,
          parameters: {},
          ports: [port('event', 'out')],
        },
        extract: step(
          [port('in', 'in'), port('doc', 'out')],
          'Extract the text of the arriving document.',
        ),
        title: step(
          [port('doc', 'in'), port('title', 'out')],
          'Write a title of at most eight words.',
        ),
        summarize: step(
          [port('doc', 'in'), port('summary', 'out')],
          'Summarize the document in five sentences.',
        ),
        render: step(
          [port('summary', 'in'), port('title', 'in'), port('html', 'out')],
          'Render the title and summary as one HTML page.',
        ),
        sink: {
          typeId: 'flowgraph/object-sink',
          objectKey: 'doc-pipeline-test-out',
          reads: false,
          parameters: {},
          ports: [port('in', 'in')],
        },
      },
      connections: Object.fromEntries([
        cable('source.event', 'extract.in'),
        cable('extract.doc', 'summarize.doc'),
        cable('extract.doc', 'title.doc'),
        cable('summarize.summary', 'render.summary'),
        cable('title.title', 'render.title'),
        cable('render.html', 'sink.in'),
      ]),
    },
    placements: {},
    bindings: {
      source: {
        objectKey: 'doc-pipeline-test-in',
        typeId: 'unixfs/fs-node',
        state: FlowgraphBindingState.BOUND,
        ports: [port('event', 'out')],
      },
      sink: {
        objectKey: 'doc-pipeline-test-out',
        typeId: 'unixfs/fs-node',
        state: FlowgraphBindingState.BOUND,
        ports: [port('in', 'in')],
      },
    },
  }
}

// withTrial is docPipeline at a pending trial revision.
export function withTrial(): FlowgraphSnapshot {
  const s = docPipeline()
  s.revision = 3n
  s.state!.trial = {
    trialId: 'trial-3',
    acceptedRevision: 2n,
    deadlineUnixSeconds: 1900000000n,
    confirmed: false,
  }
  return s
}

// withUnavailableSink is docPipeline after the sink's object was deleted.
export function withUnavailableSink(): FlowgraphSnapshot {
  const s = docPipeline()
  s.bindings!.sink = {
    objectKey: 'doc-pipeline-test-out',
    typeId: '',
    state: FlowgraphBindingState.UNAVAILABLE,
    ports: [],
  }
  return s
}

// emptyGraph is a new Flowgraph with no nodes.
export function emptyGraph(): FlowgraphSnapshot {
  return {
    revision: 1n,
    state: { name: 'New Flowgraph', nodes: {}, connections: {} },
    placements: {},
    bindings: {},
  }
}

// noop stands in for a Retry press.
export const noop = () => {}

// FlowgraphFixture is one state of the Flowgraph viewer.
export interface FlowgraphFixture {
  snapshot: FlowgraphSnapshot | null
  status: ViewerStatusProps | null
  runs: FlowgraphRunsFixture
}

// graphStates are the graph's own states, each before its first run.
const graphStates: Record<string, () => FlowgraphFixture> = {
  loaded: () => ({ snapshot: docPipeline(), status: null, runs: noRuns() }),
  trial: () => ({ snapshot: withTrial(), status: null, runs: noRuns() }),
  unavailable: () => ({
    snapshot: withUnavailableSink(),
    status: null,
    runs: noRuns(),
  }),
  empty: () => ({ snapshot: emptyGraph(), status: null, runs: noRuns() }),
  waiting: () => ({
    snapshot: null,
    status: { state: 'waiting', what: 'the Flowgraph' },
    runs: noRuns(),
  }),
  failed: () => ({
    snapshot: null,
    status: {
      state: 'failed',
      message: 'The Flowgraph could not be read: block not found.',
      retry: noop,
    },
    runs: noRuns(),
  }),
}

// FLOWGRAPH_STATES are the viewer states the fixture page renders, by name:
// the graph's states, then docPipeline in each run state.
export const FLOWGRAPH_STATES: Record<string, () => FlowgraphFixture> = {
  ...graphStates,
  ...Object.fromEntries(
    Object.entries(RUN_FIXTURES).map(([name, runs]) => [
      name,
      () => ({ snapshot: docPipeline(), status: null, runs: runs() }),
    ]),
  ),
}
