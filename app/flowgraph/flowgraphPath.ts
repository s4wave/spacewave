import type { FlowgraphRun } from '@s4wave/sdk/flowgraph/flowgraph.pb.js'

// PinnedPortTarget identifies one pinned node, port, and optional graph revision.
export interface PinnedPortTarget {
  nodeId: string
  port: string
  revision?: bigint
}

// FlowgraphTarget is what a link into a graph shows first: a node, a pinned
// node+port (optionally at a recorded revision), a run with the node it stopped
// at, or the whole graph.
export type FlowgraphTarget =
  | { kind: 'graph' }
  | { kind: 'node'; nodeId: string }
  | { kind: 'port'; nodeId: string; port: string; revision?: bigint }
  | { kind: 'run'; runKey: string }

/** parseFlowgraphPath reads the target in a Flowgraph viewer's path. */
export function parseFlowgraphPath(path: string): FlowgraphTarget {
  const parts = path.replace(/^\/+/, '').split('/').filter(Boolean)
  const [kind, ...rest] = parts
  if (
    kind === 'node' &&
    rest.length >= 3 &&
    rest[1] === 'port' &&
    rest[0] &&
    rest[2]
  ) {
    let revision: bigint | undefined
    if (rest.length >= 5 && rest[3] === 'rev' && rest[4]) {
      try {
        const parsed = BigInt(rest[4])
        if (parsed > 0n) revision = parsed
      } catch {
        // Ignore malformed revision segments and keep the pinned node and port.
      }
    }
    return { kind: 'port', nodeId: rest[0], port: rest[2], revision }
  }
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
  if (target.kind === 'node' || target.kind === 'port') return target.nodeId
  if (target.kind !== 'run') return null
  return run?.pausedNode || run?.pausedBranches?.[0]?.nodeId || null
}

/** targetPort returns the pinned port target when the link addresses a specific port. */
export function targetPort(target: FlowgraphTarget): PinnedPortTarget | null {
  if (target.kind !== 'port') return null
  return {
    nodeId: target.nodeId,
    port: target.port,
    revision: target.revision,
  }
}
