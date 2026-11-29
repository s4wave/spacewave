import { useCallback, useEffect, useMemo, useReducer } from 'react'

import type { Resource } from '@aptre/bldr-sdk/hooks/useResource.js'
import { useStreamingResource } from '@aptre/bldr-sdk/hooks/useStreamingResource.js'
import {
  PinGraphNodeOp,
  PutSceneLayerOp,
  type GraphLayer,
  type Scene,
} from '@s4wave/sdk/scene/scene.pb.js'
import {
  PinGraphNodeOpTypeID,
  PutSceneLayerOpTypeID,
} from '@s4wave/sdk/scene/scene_typeid.pb.js'
import {
  readKeyedSet,
  watchKeyedSet,
  type KeyedSet,
} from '@s4wave/sdk/world/entity-set.js'
import {
  WorldStateResource,
  type IWorldState,
} from '@s4wave/sdk/world/world-state.js'

import type { Point } from './graph-layout.js'
import { graphSource, type GraphNode } from './graph-source.js'
import {
  graphStatus,
  initialPin,
  reduceGraphWrite,
  reducePin,
  type GraphStatus,
  type PinState,
} from './scene-viewer-state.js'

// GRAPH_LAYER_ID is the id of the Scene's one graph layer.
export const GRAPH_LAYER_ID = 'graph'

// sceneGraph returns the Scene's graph layer.
function sceneGraph(scene: Scene | null | undefined): GraphLayer | null {
  const layer = scene?.layers?.find((l) => l.id === GRAPH_LAYER_ID)
  return layer?.body?.case === 'graph' ? layer.body.value : null
}

// graphTypeIds returns the type ids a graph layer's sources name.
function graphTypeIds(layer: GraphLayer | null): string[] {
  return (layer?.sources ?? []).flatMap((src) =>
    src.source?.case === 'typeId' && src.source.value ? [src.source.value] : [],
  )
}

// useGraphMembers follows the members of the graph layer over typeIds. A
// live World shares one watch per set of sources among the open viewers; a
// World snapshot is read once.
function useGraphMembers(
  worldState: Resource<IWorldState>,
  typeIds: readonly string[],
): Resource<KeyedSet<GraphNode>> {
  const id = typeIds.join('\n')
  return useStreamingResource(
    worldState,
    async function* (world, signal) {
      if (!id) return
      const source = graphSource(
        id.split('\n').map((typeId) => ({
          source: { case: 'typeId', value: typeId },
        })),
      )
      const engine = world.getEngine?.()
      if (engine) {
        yield* engine.watchShared(
          `scene-graph:${id}`,
          (shared) => watchKeyedSet(engine, source, shared),
          signal,
        )
        return
      }
      if (!(world instanceof WorldStateResource)) {
        throw new Error('This World can not list the graph.')
      }
      yield await readKeyedSet(world, source, signal)
    },
    [id],
    { reconnect: true, keepWhileLoading: true },
  )
}

// errorMessage is a refused write's reason.
function errorMessage(err: unknown): string {
  return err instanceof Error ? err.message : String(err)
}

// GraphLayerView is the graph layer as the viewer runs it.
export interface GraphLayerView {
  // status is the layer's state, as SceneViewer.tla's graph.
  status: GraphStatus
  // pin is the dragged node's pin write, as SceneViewer.tla's pin.
  pin: PinState
  // members is the watched members while the layer is set.
  members: KeyedSet<GraphNode> | null
  // fixed holds the stored pins with the pin being written over them.
  fixed: ReadonlyMap<string, Point>
  // add writes a graph layer of the given types.
  add: (typeIds: readonly string[]) => void
  // retry repeats the failed write or read.
  retry: () => void
  // drop writes a dragged node's pin.
  drop: (node: string, at: Point) => void
  // retryPin writes the failed pin again.
  retryPin: () => void
  // discardPin drops the failed pin.
  discardPin: () => void
}

// useGraphLayer runs the graph layer: it follows the watched Scene's layer
// and its members, writes an added layer until the Scene shows it, and
// writes each dropped node's pin, holding the node where it was dropped
// until the Scene shows the pin.
export function useGraphLayer(
  worldState: Resource<IWorldState>,
  sceneKey: string,
  scene: Scene | null | undefined,
): GraphLayerView {
  const world = worldState.value
  const layer = sceneGraph(scene)
  const typeIds = useMemo(() => graphTypeIds(layer), [layer])
  const members = useGraphMembers(worldState, typeIds)

  // The layer's write ends when the Scene shows the layer.
  const [write, dispatchWrite] = useReducer(reduceGraphWrite, { kind: 'idle' })
  const hasLayer = layer !== null
  useEffect(() => {
    if (hasLayer) dispatchWrite({ type: 'shown' })
  }, [hasLayer])
  const put = useCallback(
    (ids: readonly string[]) => {
      if (!world) return
      dispatchWrite({ type: 'write', typeIds: ids })
      const op = PutSceneLayerOp.create({
        objectKey: sceneKey,
        layer: {
          id: GRAPH_LAYER_ID,
          body: {
            case: 'graph',
            value: {
              sources: ids.map((typeId) => ({
                source: { case: 'typeId', value: typeId },
              })),
            },
          },
        },
      })
      world
        .applyWorldOp(PutSceneLayerOpTypeID, PutSceneLayerOp.toBinary(op), '')
        .catch((err: unknown) =>
          dispatchWrite({ type: 'failed', message: errorMessage(err) }),
        )
    },
    [world, sceneKey],
  )

  // The pin write ends when the Scene's pins show the node where it was
  // dropped.
  const stored = useMemo(() => {
    const pins = new Map<string, Point>()
    for (const [key, at] of Object.entries(layer?.pins ?? {})) {
      pins.set(key, [at.x ?? 0, at.y ?? 0, at.z ?? 0])
    }
    return pins
  }, [layer])
  const [pin, dispatchPin] = useReducer(reducePin, initialPin)
  useEffect(() => dispatchPin({ type: 'pins', pins: stored }), [stored])
  const writePin = useCallback(
    (node: string, at: Point) => {
      if (!world) return
      const op = PinGraphNodeOp.create({
        objectKey: sceneKey,
        layerId: GRAPH_LAYER_ID,
        nodeKey: node,
        position: { x: at[0], y: at[1], z: at[2] },
      })
      world
        .applyWorldOp(PinGraphNodeOpTypeID, PinGraphNodeOp.toBinary(op), '')
        .catch((err: unknown) =>
          dispatchPin({ type: 'rejected', message: errorMessage(err) }),
        )
    },
    [world, sceneKey],
  )
  const fixed = useMemo(() => {
    if (pin.kind === 'idle') return stored
    const held = new Map(stored)
    held.set(pin.node, pin.at)
    return held
  }, [stored, pin])

  const status = graphStatus(hasLayer, write, members)
  return {
    status,
    pin,
    members: hasLayer ? (members.value ?? null) : null,
    fixed,
    add: put,
    retry: () => {
      if (write.kind === 'failed') put(write.typeIds)
      else members.retry()
    },
    drop: (node, at) => {
      if (pin.kind !== 'idle') return
      dispatchPin({ type: 'drop', node, at })
      writePin(node, at)
    },
    retryPin: () => {
      if (pin.kind !== 'failed') return
      dispatchPin({ type: 'retryPin' })
      writePin(pin.node, pin.at)
    },
    discardPin: () => dispatchPin({ type: 'discardPin' }),
  }
}
