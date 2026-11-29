import type { Resource } from '@aptre/bldr-sdk/hooks/useResource.js'
import { useStreamingResource } from '@aptre/bldr-sdk/hooks/useStreamingResource.js'
import {
  readKeyedSet,
  watchKeyedSet,
  type KeyedSet,
} from '@s4wave/sdk/world/entity-set.js'
import {
  WorldStateResource,
  type IWorldState,
} from '@s4wave/sdk/world/world-state.js'

import { sceneFrameSource, type PlacedFrame } from './frame-tree.js'

// useSceneFrames follows the frame tree below root. A live World shares one
// watch per root among the open viewers of the Scene; a World snapshot is
// read once.
export function useSceneFrames(
  worldState: Resource<IWorldState>,
  root: string,
): Resource<KeyedSet<PlacedFrame>> {
  return useStreamingResource(
    worldState,
    async function* (world, signal) {
      if (!root) return
      const source = sceneFrameSource(root)
      const engine = world.getEngine?.()
      if (engine) {
        yield* engine.watchShared(
          `scene-frames:${root}`,
          (shared) => watchKeyedSet(engine, source, shared),
          signal,
        )
        return
      }
      if (!(world instanceof WorldStateResource)) {
        throw new Error('This World can not list the Scene frames.')
      }
      yield await readKeyedSet(world, source, signal)
    },
    [root],
    { reconnect: true, keepWhileLoading: true },
  )
}
