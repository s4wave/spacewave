import { Cluster } from '@go/github.com/s4wave/spacewave/forge/cluster/cluster.pb.js'
import { listObjectsWithType } from '@s4wave/sdk/world/types/types.js'
import type { IWorldState } from '@s4wave/sdk/world/world-state.js'

export interface ForgeClusterOption {
  key: string
  name: string
}

export async function loadForgeClusterOptions(
  world: IWorldState,
  signal: AbortSignal,
): Promise<ForgeClusterOption[]> {
  const keys = await listObjectsWithType(world, 'forge/cluster', signal)
  return Promise.all(
    keys.map(async (key) => {
      const obj = await world.getObject(key, signal)
      if (!obj) return { key, name: key }
      try {
        using cursor = await obj.accessWorldState(undefined, signal)
        const resp = await cursor.unmarshal(
          { blockType: 'forge/cluster' },
          signal,
        )
        if (!resp.found || !resp.data?.length) return { key, name: key }
        return { key, name: Cluster.fromBinary(resp.data).name || key }
      } finally {
        obj.release()
      }
    }),
  )
}
