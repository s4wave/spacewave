import { ObjectRef } from '../../db/bucket/bucket.pb.js'
import type { Engine } from '../world/engine.js'
import { watchWorldQuery } from '../world/world-query.js'
import type { IObjectState } from '../world/object-state.js'

/** ObjectQuery reads a typed projection from one immutable object snapshot. */
export type ObjectQuery<T> = (
  object: IObjectState,
  signal?: AbortSignal,
) => Promise<T>

/** ObjectQuerySnapshot binds a projection, or an absent object, to its World revision. */
export interface ObjectQuerySnapshot<T> {
  readonly value: T | null
  readonly seqno: bigint
}

/**
 * watchObjectQuery projects an existing World object without copying its
 * storage. It is a World query watch, so each run reads the object from one
 * tracked read snapshot, which the server replaces only after a commit that
 * changes the object, and a run on a superseded snapshot runs again on its
 * replacement. A run whose object root is unchanged skips the callback and
 * yields nothing.
 */
export async function* watchObjectQuery<T>(
  owner: Engine,
  objectKey: string,
  query: ObjectQuery<T>,
  signal?: AbortSignal,
): AsyncIterable<ObjectQuerySnapshot<T>> {
  // previous is the signature of the root the last yielded value projects.
  let previous: string | undefined
  const runs = watchWorldQuery(
    owner,
    async (world, signal): Promise<{ value: T | null } | null> => {
      using object = await world.getObject(objectKey, signal)
      const root = object ? (await object.getRootRef(signal)).rootRef : null
      const signature = !object
        ? 'missing'
        : root
          ? Array.from(ObjectRef.toBinary(root)).join(',')
          : 'empty'
      if (signature === previous) return null
      const value = object ? await query(object, signal) : null
      previous = signature
      return { value }
    },
    signal,
  )
  for await (const { seqno, value: run } of runs) {
    if (run) yield { seqno, value: run.value }
  }
}
