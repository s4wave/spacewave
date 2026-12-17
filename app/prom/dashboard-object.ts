import { Dashboard } from '@s4wave/sdk/prom/prom.pb.js'
import type { IWorldState } from '@s4wave/sdk/world/world-state.js'

// watchDashboardObject yields the Dashboard stored at objectKey, read from
// the World without the metrics plugin, and again at each new revision of
// the object. The object's root block is the Dashboard message; a Dashboard
// without a root block has no panels. It ends when the object is absent.
export async function* watchDashboardObject(
  world: IWorldState,
  objectKey: string,
  signal: AbortSignal,
): AsyncIterable<Dashboard> {
  if (!objectKey) return
  const objectState = await world.getObject(objectKey, signal)
  if (!objectState) return
  using object = objectState
  let revision = (await object.getRootRef(signal)).rev ?? 0n
  for (;;) {
    {
      using cursor = await object.accessWorldState(undefined, signal)
      const resp = await cursor.getBlock({}, signal)
      yield resp.found && resp.data ? Dashboard.fromBinary(resp.data) : {}
    }
    revision =
      (await object.waitRev(revision + 1n, false, signal)).rev ?? revision
  }
}
