import { Engine } from './engine.js'
import type { IWorldState, WorldStateResource } from './world-state.js'

/**
 * WorldQuery reads one bounded answer from an immutable World snapshot. signal
 * aborts the read when its watch ends.
 */
export type WorldQuery<T> = (
  world: IWorldState,
  signal: AbortSignal,
) => Promise<T>

/** WorldQuerySnapshot binds a query result to the World revision it read. */
export interface WorldQuerySnapshot<T> {
  readonly value: T
  readonly seqno: bigint
}

/**
 * watchWorldQuery runs a query on the World head, then again after each commit
 * that changes what the previous run read. Every run reads one read snapshot,
 * so its result is consistent, and the server records the snapshot's reads to
 * decide when to run again. The iterator retains its own Engine reference and
 * releases every snapshot before yielding. The server sends the next snapshot
 * only after that release, so a run finishes however often the World changes,
 * and the next run covers every change since.
 *
 * Watches of one owner with the same key share one run of the query. The key
 * must identify everything the query reads. Without a key, the watch runs
 * alone.
 */
export function watchWorldQuery<T>(
  owner: Engine,
  query: WorldQuery<T>,
  signal?: AbortSignal,
  key?: string,
): AsyncIterable<WorldQuerySnapshot<T>> {
  if (key === undefined) {
    return runWorldQuery(owner, query, signal)
  }
  return owner.watchShared(
    'world-query:' + key,
    (shared) => runWorldQuery(owner, query, shared),
    signal,
  )
}

// runWorldQuery runs one watch of query on its own Engine reference. A watch
// without a signal reads with a signal of its own that aborts when the watch
// ends, so no signal outlives the watch or is shared between watches.
async function* runWorldQuery<T>(
  owner: Engine,
  query: WorldQuery<T>,
  signal?: AbortSignal,
): AsyncIterable<WorldQuerySnapshot<T>> {
  const own = new AbortController()
  const read = signal ?? own.signal
  try {
    using engine = new Engine(owner.resourceRef.createRef(owner.id))
    for await (const world of engine.watchWorldState(read)) {
      // Pin the result to the snapshot's revision, then release the snapshot.
      // A server older than wait_for_release releases a snapshot once it has
      // sent the next one, so a run that failed because its snapshot was
      // released runs again on the replacement the stream holds. Any other
      // failure ends the watch. A call
      // the release overtook retires the snapshot as it fails, so the reason
      // is set before the failure reaches this catch (WorldQuerySnapshot.tla).
      let snapshot: WorldQuerySnapshot<T>
      try {
        const { seqno } = await world.getSeqno(read)
        snapshot = { seqno, value: await query(world, read) }
      } catch (err) {
        if (read.aborted || !superseded(world)) throw err
        continue
      } finally {
        world[Symbol.dispose]()
      }

      read.throwIfAborted()
      yield snapshot
    }
  } finally {
    own.abort()
  }
}

// superseded reports whether the server released world, a snapshot from
// watchWorldState, which it does once the next snapshot is on the stream. The
// release reaches the handle through a refused route, a call that failed with
// ERR_RESOURCE_RELEASED, or the release notice, whichever comes first.
function superseded(world: WorldStateResource): boolean {
  const reason = world.resourceRef.releaseReason
  return reason === 'server-released' || reason === 'route-refused'
}
