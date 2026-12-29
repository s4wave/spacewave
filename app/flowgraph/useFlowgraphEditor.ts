import { useCallback, useMemo, useState } from 'react'

import type {
  FlowgraphSnapshot,
  FlowgraphTrial,
  GetFlowgraphCatalogResponse,
  UpdateFlowgraphRequest,
} from '@s4wave/sdk/flowgraph/flowgraph.pb.js'
import type { FlowgraphHandle } from '@s4wave/sdk/flowgraph/flowgraph.js'
import { StaleRevisionError } from '@s4wave/sdk/flowgraph/stale-revision-error.js'
import { toast } from '@s4wave/web/ui/toast.js'

import { cableId, type PortRef } from './flowgraphGraph.js'

// StaleEditConflict records an optimistic-concurrency rejection from the backend.
export interface StaleEditConflict {
  expectedRevision: bigint
  currentRevision: bigint
  current: FlowgraphSnapshot
}

// FlowgraphEditor is the writes and catalog reads the patch bay performs.
export interface FlowgraphEditor {
  busy: boolean
  // staleConflict is non-null after the backend rejects a stale edit.
  staleConflict?: StaleEditConflict | null
  dismissStaleConflict?: () => void
  // catalog lists the node templates and presets this graph may add.
  catalog: (signal: AbortSignal) => Promise<GetFlowgraphCatalogResponse>
  // apply commits one UpdateFlowgraphRequest against the graph's current state
  // and reports whether it landed.
  apply: (update: UpdateFlowgraphRequest) => Promise<boolean>
  connect: (from: PortRef, to: PortRef) => Promise<void>
  disconnect: (connectionId: string) => Promise<void>
  removeNode: (nodeId: string) => Promise<void>
  confirmTrial: (trial: FlowgraphTrial) => Promise<void>
  cancelRun: (runKey: string) => Promise<void>
  resumeRun: (runKey: string) => Promise<void>
}

// useFlowgraphEditor returns the editor for a Flowgraph handle. When revision
// is nonzero, connect, disconnect, and removeNode supply expectedRevision so
// concurrent edits are rejected cleanly rather than silently overwritten.
export function useFlowgraphEditor(
  handle: FlowgraphHandle | null | undefined,
  revision = 0n,
): FlowgraphEditor {
  const [busy, setBusy] = useState(false)
  const [staleConflict, setStaleConflict] = useState<StaleEditConflict | null>(
    null,
  )

  const dismissStaleConflict = useCallback(() => setStaleConflict(null), [])

  // write runs one write unless another is in flight.
  const write = useCallback(
    async (
      apply: (h: FlowgraphHandle) => Promise<unknown>,
      errMessage: string,
    ) => {
      if (!handle || busy) return false
      setBusy(true)
      try {
        await apply(handle)
        setStaleConflict(null)
        return true
      } catch (err) {
        if (err instanceof StaleRevisionError) {
          setStaleConflict({
            expectedRevision: err.expected,
            currentRevision: err.current.revision ?? 0n,
            current: err.current,
          })
        }
        toast.error(err instanceof Error ? err.message : errMessage)
        return false
      } finally {
        setBusy(false)
      }
    },
    [busy, handle],
  )

  // attachRevision preserves any caller-supplied expectedRevision (such as a
  // form draft revision) and otherwise guards against concurrent edits.
  const attachRevision = useCallback(
    (update: UpdateFlowgraphRequest): UpdateFlowgraphRequest =>
      update.expectedRevision !== undefined || revision === 0n
        ? update
        : { ...update, expectedRevision: revision },
    [revision],
  )

  // commit applies one authored update, attaching expectedRevision when set.
  const commit = useCallback(
    async (update: UpdateFlowgraphRequest, errMessage: string) => {
      await write((h) => h.update(attachRevision(update)), errMessage)
    },
    [attachRevision, write],
  )

  const catalog = useCallback(
    (signal: AbortSignal) =>
      handle
        ? handle.getCatalog(signal)
        : Promise.reject(new Error('The Flowgraph is not open')),
    [handle],
  )

  const apply = useCallback(
    (update: UpdateFlowgraphRequest) =>
      write(
        (h) => h.update(attachRevision(update)),
        'Failed to change the Flowgraph',
      ),
    [attachRevision, write],
  )

  const connect = useCallback(
    (from: PortRef, to: PortRef) =>
      commit(
        {
          setConnections: {
            [cableId(from, to)]: {
              outputNode: from.nodeId,
              outputPort: from.port,
              inputNode: to.nodeId,
              inputPort: to.port,
            },
          },
        },
        'Failed to connect ports',
      ),
    [commit],
  )

  const disconnect = useCallback(
    (connectionId: string) =>
      commit({ removeConnectionIds: [connectionId] }, 'Failed to remove cable'),
    [commit],
  )

  const removeNode = useCallback(
    (nodeId: string) =>
      commit({ removeNodeIds: [nodeId] }, 'Failed to remove node'),
    [commit],
  )

  const confirmTrial = useCallback(
    (trial: FlowgraphTrial) =>
      commit(
        { setTrial: { ...trial, confirmed: true } },
        'Failed to confirm trial revision',
      ),
    [commit],
  )

  const cancelRun = useCallback(
    async (runKey: string) => {
      await write((h) => h.cancelRun(runKey), 'Failed to cancel the run')
    },
    [write],
  )

  const resumeRun = useCallback(
    async (runKey: string) => {
      await write((h) => h.resumeRun(runKey), 'Failed to resume the run')
    },
    [write],
  )

  return useMemo(
    () => ({
      busy,
      staleConflict,
      dismissStaleConflict,
      catalog,
      apply,
      connect,
      disconnect,
      removeNode,
      confirmTrial,
      cancelRun,
      resumeRun,
    }),
    [
      busy,
      staleConflict,
      dismissStaleConflict,
      catalog,
      apply,
      connect,
      disconnect,
      removeNode,
      confirmTrial,
      cancelRun,
      resumeRun,
    ],
  )
}
