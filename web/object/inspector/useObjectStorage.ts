import {
  useResource,
  type Resource,
} from '@aptre/bldr-sdk/hooks/useResource.js'
import type { IWorldState } from '@s4wave/sdk/world/world-state.js'
import type { InspectObjectStorageResponse } from '@s4wave/sdk/world/world.pb.js'

// useObjectStorage inspects how much of an object's data local storage holds.
// With fetchMissing the server first asks peers for the missing blocks.
export function useObjectStorage(
  world: Resource<IWorldState>,
  objectKey: string,
  fetchMissing: boolean,
): Resource<InspectObjectStorageResponse> {
  return useResource(
    world,
    async (state, signal) =>
      state
        ? await state.inspectObjectStorage({ objectKey, fetchMissing }, signal)
        : null,
    [objectKey, fetchMissing],
  )
}
