import { useEffect, useMemo, useState, useSyncExternalStore } from 'react'

import type { Resource } from '@aptre/bldr-sdk/hooks/useResource.js'
import {
  TimeSeriesHandle,
  TimeSeriesTypeID,
} from '@s4wave/sdk/timeseries/timeseries.js'
import type { IWorldState } from '@s4wave/sdk/world/world-state.js'

import { HISTORY_MS, SceneHistory } from './pose-history.js'

// usePoseHistory watches the stored history of each recorder in recorders
// while wanted holds, from an hour before the watch starts, and returns the
// store the canvas and the time bar read. The returned object changes with
// each response. A change to the recorder set restarts the watches.
export function usePoseHistory(
  worldState: Resource<IWorldState>,
  recorders: string[],
  wanted: boolean,
): { history: SceneHistory; version: number } {
  const [history] = useState(() => new SceneHistory())
  const names = recorders.join('\0')
  const world = worldState.value
  useEffect(() => {
    if (!world || !names || !wanted) return
    const keys = names.split('\0')
    const stop = new AbortController()
    const minTime = BigInt(Date.now() - HISTORY_MS)
    for (const key of keys) {
      void watchRecorder(world, key, minTime, history, stop.signal)
    }
    return () => {
      stop.abort()
      history.clear()
    }
  }, [world, names, wanted, history])

  const version = useSyncExternalStore(history.subscribe, history.getVersion)
  return useMemo(() => ({ history, version }), [history, version])
}

// watchRecorder runs one WatchSegments call into history until signal ends.
// A failed watch keeps its reason until the watches restart.
async function watchRecorder(
  world: IWorldState,
  key: string,
  minTime: bigint,
  history: SceneHistory,
  signal: AbortSignal,
): Promise<void> {
  history.open(key)
  try {
    const access = await world.accessTypedObject(key, signal)
    if (!access.resourceId || access.typeId !== TimeSeriesTypeID) {
      throw new Error('The recorder names no TimeSeries.')
    }
    using series = new TimeSeriesHandle(
      world.getResourceRef().createRef(access.resourceId),
    )
    for await (const resp of series.watchSegments({ minTime }, signal)) {
      if (signal.aborted) return
      history.apply(key, resp)
    }
    throw new Error('The history watch closed.')
  } catch (err) {
    if (signal.aborted) return
    history.fail(key, err instanceof Error ? err.message : String(err))
  }
}
