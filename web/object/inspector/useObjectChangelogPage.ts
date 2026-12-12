import {
  useResource,
  type Resource,
} from '@aptre/bldr-sdk/hooks/useResource.js'
import type { IWorldState } from '@s4wave/sdk/world/world-state.js'
import type { ListObjectChangelogResponse } from '@s4wave/sdk/world/world.pb.js'

// HISTORY_PAGE_SIZE is the number of changes one History page lists.
export const HISTORY_PAGE_SIZE = 25

// useObjectChangelogPage lists one page of an object's changes, older than
// the before cursor, or the newest page when before is 0.
export function useObjectChangelogPage(
  world: Resource<IWorldState>,
  objectKey: string,
  before: bigint,
): Resource<ListObjectChangelogResponse> {
  return useResource(
    world,
    async (state, signal) =>
      state
        ? await state.listObjectChangelog(
            { objectKey, beforeSeqno: before, limit: HISTORY_PAGE_SIZE },
            signal,
          )
        : null,
    [objectKey, before],
  )
}
