import type { Resource } from '@aptre/bldr-sdk/hooks/useResource.js'
import type { IWorldState } from '@s4wave/sdk/world/world-state.js'
import { GraphEdgeBucketDirection } from '@s4wave/sdk/world/world.pb.js'
import { useWorldQuery } from '@s4wave/web/hooks/useWorldQuery.js'

import {
  groupRelations,
  relationEndKeys,
  type RelationGroup,
} from './relations.js'

// relationLimit bounds the relations read in each direction of one object.
export const relationLimit = 200

// ObjectRelations is an object and its relations, grouped for the graph and
// the list.
export interface ObjectRelations {
  objectKey: string
  typeId: string
  title: string
  groups: RelationGroup[]
  // truncated is set when the object has relations past the read limit.
  truncated: boolean
}

// readObjectRelations reads the relations of each key in both directions, up
// to limit each way, and what the types at both ends declare, in key order.
export async function readObjectRelations(
  state: IWorldState,
  keys: readonly string[],
  limit: number,
  signal?: AbortSignal,
): Promise<ObjectRelations[]> {
  const edges = await state.listGraphEdgeBuckets([...keys], limit, {
    direction: GraphEdgeBucketDirection.BOTH,
    abortSignal: signal,
  })
  const buckets = keys.map((_, i) => edges.buckets?.[i])
  const ends = new Set<string>(keys)
  for (const bucket of buckets) {
    for (const key of relationEndKeys(bucket)) ends.add(key)
  }
  const metadata = await state.getObjectMetadataBatch(
    Array.from(ends),
    signal,
    true,
  )
  const byKey = new Map(metadata.map((md) => [md.objectKey ?? '', md]))
  return keys.map((objectKey, i) => {
    const bucket = buckets[i]
    const self = byKey.get(objectKey)
    return {
      objectKey,
      typeId: self?.typeId ?? '',
      title: self?.declaration?.title ?? '',
      groups: groupRelations(bucket, byKey),
      truncated: !!(bucket?.outgoingTruncated || bucket?.incomingTruncated),
    }
  })
}

// useObjectRelations reads an object's relations in both directions, up to
// relationLimit each way, and what the types at both ends declare, from one
// World revision, again on each revision.
export function useObjectRelations(
  world: Resource<IWorldState>,
  objectKey: string,
): Resource<ObjectRelations> {
  return useWorldQuery(
    world,
    async (state, signal): Promise<ObjectRelations> => {
      const [relations] = await readObjectRelations(
        state,
        [objectKey],
        relationLimit,
        signal,
      )
      return relations
    },
    [objectKey],
  )
}
