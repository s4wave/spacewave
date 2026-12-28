import { useCallback, useMemo, useState } from 'react'

import type { Resource } from '@aptre/bldr-sdk/hooks/useResource.js'
import { useStreamingResource } from '@aptre/bldr-sdk/hooks/useStreamingResource.js'
import type { FlowgraphHandle } from '@s4wave/sdk/flowgraph/flowgraph.js'

import type { CableValues } from './FlowgraphCableValue.js'
import { pickedRunKey, type RunPick } from './flowgraphRuns.js'
import type { FlowgraphRunsView } from './FlowgraphViewer.js'

// noRun is the stream of a pick that shows no run.
async function* noRun() {}

/**
 * useFlowgraphRuns follows the graph's run list and the run the canvas
 * shows. The canvas starts on initialPick, normally the newest run, and
 * follows each new one until the person picks another run or hides it.
 */
export function useFlowgraphRuns(
  handle: Resource<FlowgraphHandle>,
  initialPick: RunPick,
): FlowgraphRunsView {
  const [pick, setPick] = useState<RunPick>(initialPick)

  // Watch the newest runs, folded into one list by the handle.
  const listFactory = useCallback(
    (h: FlowgraphHandle, signal: AbortSignal) => h.watchRuns(0, signal),
    [],
  )
  const list = useStreamingResource(handle, listFactory, [], {
    reconnect: true,
  })

  // Watch the shown run's stored state.
  const runKey = pickedRunKey(pick, list.value?.runs)
  const runFactory = useCallback(
    (h: FlowgraphHandle, signal: AbortSignal) =>
      runKey ? h.watchRun(runKey, signal) : noRun(),
    [runKey],
  )
  const run = useStreamingResource(handle, runFactory, [runKey], {
    reconnect: true,
  })

  // Follow the values on the graph's cables.
  const flowgraph = handle.value
  const values = useMemo<CableValues | null>(
    () =>
      flowgraph
        ? {
            watchValue: (key, connectionId, signal) =>
              flowgraph.watchValue(key, connectionId, signal),
            watchTrack: (nodeId, port, signal) =>
              flowgraph.watchNodeTrack(nodeId, port, signal),
          }
        : null,
    [flowgraph],
  )

  return {
    values,
    list: list.value ?? null,
    error: list.error?.message ?? null,
    retry: list.retry,
    pick,
    onPick: setPick,
    run: runKey ? (run.value ?? null) : null,
    runError: runKey ? (run.error?.message ?? null) : null,
    runRetry: run.retry,
  }
}
