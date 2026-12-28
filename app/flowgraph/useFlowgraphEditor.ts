import { useCallback, useMemo, useState } from 'react'

import { toast } from '@s4wave/web/ui/toast.js'
import type {
  FlowgraphTrial,
  GetFlowgraphCatalogResponse,
  UpdateFlowgraphRequest,
} from '@s4wave/sdk/flowgraph/flowgraph.pb.js'
import type { FlowgraphHandle } from '@s4wave/sdk/flowgraph/flowgraph.js'

import { cableId, type PortRef } from './flowgraphGraph.js'

// FlowgraphEditor writes authored changes to a Flowgraph. busy is true while
// one write is in flight; each action is a no-op until it settles.
export interface FlowgraphEditor {
  busy: boolean
  // catalog reads the nodes and presets the graph may add.
  catalog: (signal: AbortSignal) => Promise<GetFlowgraphCatalogResponse>
  // apply commits one authored change and reports whether it landed.
  apply: (update: UpdateFlowgraphRequest) => Promise<boolean>
  connect: (from: PortRef, to: PortRef) => Promise<void>
  disconnect: (connectionId: string) => Promise<void>
  removeNode: (nodeId: string) => Promise<void>
  confirmTrial: (trial: FlowgraphTrial) => Promise<void>
  cancelRun: (runKey: string) => Promise<void>
  resumeRun: (runKey: string) => Promise<void>
}

// useFlowgraphEditor returns the editor for a Flowgraph handle. A failed
// write shows its error as a toast; the watched snapshot stays the truth.
export function useFlowgraphEditor(
  handle: FlowgraphHandle | null | undefined,
): FlowgraphEditor {
  const [busy, setBusy] = useState(false)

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
        return true
      } catch (err) {
        toast.error(err instanceof Error ? err.message : errMessage)
        return false
      } finally {
        setBusy(false)
      }
    },
    [busy, handle],
  )

  // commit applies one authored update.
  const commit = useCallback(
    async (update: UpdateFlowgraphRequest, errMessage: string) => {
      await write((h) => h.update(update), errMessage)
    },
    [write],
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
      write((h) => h.update(update), 'Failed to change the Flowgraph'),
    [write],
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
