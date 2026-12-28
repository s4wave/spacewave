import type { FlowgraphRun } from '@s4wave/sdk/flowgraph/flowgraph.pb.js'

// FlowgraphTarget is what a link into a graph shows first: a node, a run with
// the node it stopped at, or the whole graph.
export type FlowgraphTarget =
  | { kind: 'graph' }
  | { kind: 'node'; nodeId: string }
  | { kind: 'run'; runKey: string }

/** parseFlowgraphPath reads the target in a Flowgraph viewer's path. */
export function parseFlowgraphPath(path: string): FlowgraphTarget {
  const [kind, ...rest] = path.replace(/^\/+/, '').split('/')
  const value = rest.join('/')
  if (kind === 'node' && value) return { kind: 'node', nodeId: value }
  if (kind === 'run' && value) return { kind: 'run', runKey: value }
  return { kind: 'graph' }
}

/** flowgraphRunRoute is the object route that opens a run of a graph. */
export function flowgraphRunRoute(flowgraphKey: string, runKey: string) {
  return `${flowgraphKey}/-/run/${runKey}`
}

/**
 * targetNode is the node a link selects: the one it names, or the one its run
 * stopped at. A run that has not stopped selects none.
 */
export function targetNode(
  target: FlowgraphTarget,
  run: FlowgraphRun | null,
): string | null {
  if (target.kind === 'node') return target.nodeId
  if (target.kind !== 'run') return null
  return run?.pausedNode || run?.pausedBranches?.[0]?.nodeId || null
}
