import { useCallback, useEffect, useReducer } from 'react'

import type { Resource } from '@aptre/bldr-sdk/hooks/useResource.js'
import { useStreamingResource } from '@aptre/bldr-sdk/hooks/useStreamingResource.js'
import { PutSceneLayerOp, type Scene } from '@s4wave/sdk/scene/scene.pb.js'
import { PutSceneLayerOpTypeID } from '@s4wave/sdk/scene/scene_typeid.pb.js'
import {
  readKeyedSet,
  watchKeyedSet,
  type KeyedSet,
} from '@s4wave/sdk/world/entity-set.js'
import {
  WorldStateResource,
  type IWorldState,
} from '@s4wave/sdk/world/world-state.js'

import {
  FLOWGRAPH_LAYER_ID,
  flowgraphOverlaySource,
  sceneFlowgraphLayer,
  type FlowgraphOverlayData,
} from './flowgraph-layer.js'
import {
  flowgraphStatus,
  reduceFlowgraphWrite,
  type FlowgraphStatus,
} from './scene-viewer-state.js'

function useFlowgraphData(
  worldState: Resource<IWorldState>,
  flowgraphKey: string,
): Resource<KeyedSet<FlowgraphOverlayData>> {
  return useStreamingResource(
    worldState,
    async function* (world, signal) {
      if (!flowgraphKey) return
      const source = flowgraphOverlaySource(flowgraphKey)
      const engine = world.getEngine?.()
      if (engine) {
        yield* engine.watchShared(
          `scene-flowgraph:${flowgraphKey}`,
          (shared) => watchKeyedSet(engine, source, shared),
          signal,
        )
        return
      }
      if (!(world instanceof WorldStateResource)) {
        throw new Error('This World cannot read the Flowgraph.')
      }
      yield await readKeyedSet(world, source, signal)
    },
    [flowgraphKey],
    { reconnect: true, keepWhileLoading: true },
  )
}

function errorMessage(err: unknown): string {
  return err instanceof Error ? err.message : String(err)
}

// FlowgraphLayerView is the Flowgraph overlay layer as SceneViewer runs it.
export interface FlowgraphLayerView {
  readonly status: FlowgraphStatus
  readonly flowgraphKey: string | null
  readonly data: FlowgraphOverlayData | null
  readonly add: (flowgraphKey: string) => void
  readonly retry: () => void
}

// useFlowgraphLayer watches the Scene's Flowgraph layer, reads its nodes and
// placements without polling, and writes a chosen Flowgraph key on add.
export function useFlowgraphLayer(
  worldState: Resource<IWorldState>,
  sceneKey: string,
  scene: Scene | null | undefined,
): FlowgraphLayerView {
  const world = worldState.value
  const layer = sceneFlowgraphLayer(scene)
  const flowgraphKey = layer?.flowgraphKey ?? ''
  const watched = useFlowgraphData(worldState, flowgraphKey)

  const [write, dispatchWrite] = useReducer(reduceFlowgraphWrite, {
    kind: 'idle',
  })
  const hasLayer = layer !== null
  useEffect(() => {
    if (flowgraphKey) dispatchWrite({ type: 'shown', flowgraphKey })
  }, [flowgraphKey])

  const put = useCallback(
    (key: string) => {
      const trimmed = key.trim()
      if (!world || !trimmed) return
      dispatchWrite({ type: 'write', flowgraphKey: trimmed })
      const op = PutSceneLayerOp.create({
        objectKey: sceneKey,
        layer: {
          id: layer?.id ?? FLOWGRAPH_LAYER_ID,
          body: {
            case: 'flowgraph',
            value: { flowgraphKey: trimmed },
          },
        },
      })
      world
        .applyWorldOp(PutSceneLayerOpTypeID, PutSceneLayerOp.toBinary(op), '')
        .catch((err: unknown) =>
          dispatchWrite({ type: 'failed', message: errorMessage(err) }),
        )
    },
    [world, sceneKey, layer?.id],
  )

  const data =
    hasLayer && watched.value
      ? (watched.value.rows.get(flowgraphKey) ?? null)
      : null
  const missingError =
    hasLayer && watched.value && watched.value.complete && !data
      ? new Error(`Flowgraph ${flowgraphKey} not found`)
      : null
  const status = flowgraphStatus(hasLayer, write, {
    error: watched.error ?? missingError,
    value: data,
  })

  return {
    status,
    flowgraphKey: hasLayer ? flowgraphKey : null,
    data,
    add: put,
    retry: () => {
      if (write.kind === 'failed') put(write.flowgraphKey)
      else watched.retry()
    },
  }
}
