import { useCallback, useMemo, useState } from 'react'

import { toast } from '@s4wave/web/ui/toaster.js'
import type { FlowgraphTrial } from '@s4wave/sdk/flowgraph/flowgraph.pb.js'
import type { FlowgraphHandle } from '@s4wave/sdk/flowgraph/flowgraph.js'

import { cableId, type PortRef } from './flowgraphGraph.js'

// FlowgraphEditor writes authored changes to a Flowgraph. busy is true while
// one write is in flight; each action is a no-op until it settles.
export interface FlowgraphEditor {
  busy: boolean
  connect: (from: PortRef, to: PortRef) => Promise<void>
  disconnect: (connectionId: string) => Promise<void>
  removeNode: (nodeId: string) => Promise<void>
  confirmTrial: (trial: FlowgraphTrial) => Promise<void>
}

// useFlowgraphEditor returns the editor for a Flowgraph handle. A failed
// write shows its error as a toast; the watched snapshot stays the truth.
export function useFlowgraphEditor(
  handle: FlowgraphHandle | null | undefined,
): FlowgraphEditor {
  const [busy, setBusy] = useState(false)

  // commit applies one update unless another is in flight.
  const commit = useCallback(
    async (
      update: Parameters<FlowgraphHandle['update']>[0],
      errMessage: string,
    ) => {
      if (!handle || busy) return
      setBusy(true)
      try {
        await handle.update(update)
      } catch (err) {
        toast.error(err instanceof Error ? err.message : errMessage)
      } finally {
        setBusy(false)
      }
    },
    [busy, handle],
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

  return useMemo(
    () => ({ busy, connect, disconnect, removeNode, confirmTrial }),
    [busy, connect, disconnect, removeNode, confirmTrial],
  )
}
