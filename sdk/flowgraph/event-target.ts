/** FlowgraphEventRef pins one recorded event to the exact graph, revision, node, and port that produced it. */
export interface FlowgraphEventRef {
  eventId: string
  flowgraphKey: string
  flowgraphRevision: bigint
  nodeId: string
  port: string
  capturedAt?: Date
  summary?: string
}

/**
 * flowgraphEventRoute encodes a pinned event reference as a Flowgraph viewer
 * object route so reopening an old event preserves its original node, port,
 * and revision even after a viewer binding replaces the detector.
 */
export function flowgraphEventRoute(ref: FlowgraphEventRef): string {
  const base = `${ref.flowgraphKey}/-/node/${ref.nodeId}/port/${ref.port}`
  return ref.flowgraphRevision > 0n
    ? `${base}/rev/${ref.flowgraphRevision.toString()}`
    : base
}
