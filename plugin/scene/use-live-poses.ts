import { useEffect, useMemo, useState, useSyncExternalStore } from 'react'

import type { Resource } from '@aptre/bldr-sdk/hooks/useResource.js'
import { FlowgraphPlacements } from '@s4wave/sdk/flowgraph/flowgraph.pb.js'
import { FlowgraphHandle } from '@s4wave/sdk/flowgraph/flowgraph.js'
import type { LivePose } from '@s4wave/sdk/scene/scene.pb.js'
import type { KeyedSet } from '@s4wave/sdk/world/entity-set.js'
import type { IWorldState } from '@s4wave/sdk/world/world-state.js'

import type { PlacedFrame } from './frame-tree.js'
import {
  LivePoses,
  findRecorder,
  parseTrackKey,
  trackKey,
} from './live-poses.js'
import { FlowgraphTypeID } from '@s4wave/sdk/flowgraph/flowgraph_typeid.pb.js'

// useLivePoses follows the pose track of every frame below the Scene's root
// that names one, one watch per track, and returns the store the canvas and
// the placed list read. The returned object changes with any frame's
// LiveState, not with each pose.
export function useLivePoses(
  worldState: Resource<IWorldState>,
  frames: KeyedSet<PlacedFrame> | null | undefined,
): { poses: LivePoses; version: number } {
  const [poses] = useState(() => new LivePoses())
  useEffect(() => () => poses.dispose(), [poses])

  // The tracks the frames name, as one string of sorted track keys, so a
  // new revision naming the same tracks leaves their watches running.
  const names = useMemo(() => {
    const keys = new Set<string>()
    for (const row of frames?.rows.values() ?? []) {
      const live = row.frame?.livePose
      if (live?.flowgraphKey && live.nodeId && live.port) {
        keys.add(trackKey(live))
      }
    }
    return [...keys].sort().join('\0')
  }, [frames])

  const world = worldState.value
  useEffect(() => {
    if (!world || !names) return
    const keys = names.split('\0')
    const stop = new AbortController()
    for (const key of keys) {
      void followTrack(world, key, parseTrackKey(key), poses, stop.signal)
    }
    return () => {
      stop.abort()
      for (const key of keys) poses.drop(key)
    }
  }, [world, names, poses])

  const version = useSyncExternalStore(
    poses.subscribeStates,
    poses.getStatesVersion,
  )
  return useMemo(() => ({ poses, version }), [poses, version])
}

// followTrack follows one pose track until signal ends. It watches the
// track's Flowgraph and subscribes again whenever the node's placement
// changes, since the server reads the placement once per watch. Each
// snapshot also names the recorder, if any, that stores the track. A watch that
// fails ends the track with its reason until the placement or the Device
// changes, so a refused track does not retry in a loop.
async function followTrack(
  world: IWorldState,
  key: string,
  live: LivePose,
  poses: LivePoses,
  signal: AbortSignal,
): Promise<void> {
  const fail = (err: unknown) => {
    if (signal.aborted) return
    const message = err instanceof Error ? err.message : String(err)
    poses.dispatch(key, { kind: 'failed', message })
  }
  try {
    const access = await world.accessTypedObject(live.flowgraphKey!, signal)
    if (!access.resourceId || access.typeId !== FlowgraphTypeID) {
      throw new Error('The tracked frame names no Flowgraph.')
    }
    using graph = new FlowgraphHandle(
      world.getResourceRef().createRef(access.resourceId),
    )
    let watch: AbortController | undefined
    let placed: FlowgraphPlacements | undefined
    let first = true
    try {
      for await (const snapshot of graph.watch(signal)) {
        poses.setRecorder(key, findRecorder(snapshot.state, live))
        const next = snapshot.placements?.[live.nodeId!]
        if (!first && FlowgraphPlacements.equals(placed, next)) continue
        first = false
        placed = next
        watch?.abort()
        watch = new AbortController()
        void watchTrack(
          graph,
          key,
          live,
          poses,
          AbortSignal.any([signal, watch.signal]),
        )
      }
    } finally {
      watch?.abort()
    }
    throw new Error('The Flowgraph watch closed.')
  } catch (err) {
    fail(err)
  }
}

// watchTrack runs one WatchNodeTrack call into poses until signal ends.
async function watchTrack(
  graph: FlowgraphHandle,
  key: string,
  live: LivePose,
  poses: LivePoses,
  signal: AbortSignal,
): Promise<void> {
  poses.dispatch(key, { kind: 'subscribe' })
  try {
    for await (const event of graph.watchNodeTrack(
      live.nodeId!,
      live.port!,
      signal,
    )) {
      if (signal.aborted) return
      poses.dispatch(key, { kind: 'watch', event })
    }
    throw new Error('The track watch closed.')
  } catch (err) {
    if (signal.aborted) return
    const message = err instanceof Error ? err.message : String(err)
    poses.dispatch(key, { kind: 'failed', message })
  }
}
