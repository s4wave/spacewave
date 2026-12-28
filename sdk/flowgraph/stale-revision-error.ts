import type { FlowgraphSnapshot } from './flowgraph.pb.js'

/**
 * StaleRevisionError reports an edit the backend refused because another client
 * changed the Flowgraph after the revision the edit expected. Nothing was
 * written. current is the graph to redo the edit from.
 */
export class StaleRevisionError extends Error {
  override readonly name = 'StaleRevisionError'

  constructor(
    readonly expected: bigint,
    readonly current: FlowgraphSnapshot,
  ) {
    super(
      `the flowgraph is at revision ${current.revision ?? 0n}, not the expected revision ${expected}`,
    )
  }
}
