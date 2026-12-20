import { useCallback } from 'react'

import {
  useResource,
  type Resource,
} from '@aptre/bldr-sdk/hooks/useResource.js'
import { useStreamingResource } from '@aptre/bldr-sdk/hooks/useStreamingResource.js'
import { DeviceTypeID } from '@s4wave/sdk/device/device_typeid.pb.js'
import type { IWorldState } from '@s4wave/sdk/world/world-state.js'
import { useWorldQuery } from '@s4wave/web/hooks/useWorldQuery.js'
import { useStateAtomValue } from '@s4wave/web/state/persist-store.js'

import { watchDevices } from '../scene/worker-devices.js'
import {
  hostStatus,
  osHostDevice,
  type OSHostConnector,
  type OSHostDevice,
  type OSHostLink,
  type OSHostList,
  type OSHostTransport,
} from './os-host.js'
import type { OSHostState } from './os-host-context.js'

/** OSHostInput is what an OS Config's host choice reads. */
export interface OSHostInput {
  workspaceKey: string
  spaceId: string
  worldState: Resource<IWorldState>
  // space is the Space this client mounted, which serves its own Device.
  space: OSHostTransport | null
  // localPeer is this client's session peer, or empty while unknown.
  localPeer: string
  // peerKnown is false while the session peer is still being read.
  peerKnown: boolean
  connector: OSHostConnector
}

/**
 * useOSHost lists the Space's Devices as hosts, remembers the host chosen
 * for one OS Config in the tab's state and links it. The choice changes
 * only through choose; a host that leaves or goes offline stays chosen.
 * Cost while open: one Device list watch, one availability watch per
 * Device and one link to the chosen host.
 */
export function useOSHost(p: OSHostInput): OSHostState {
  // List the Space's Devices, then watch each one's readiness as a host.
  const listed = useWorldQuery(
    p.worldState,
    (world, signal) => world.listObjectsWithType(DeviceTypeID, signal),
    [],
  )
  const keys = listed.value
  const { localPeer } = p
  const watched = useStreamingResource(
    p.worldState,
    (world, signal) =>
      watchDevices(world, keys ?? [], signal, (key, availability) =>
        osHostDevice(key, availability, localPeer, p.spaceId),
      ),
    [keys, localPeer, p.spaceId],
  )

  // Remember the choice per OS Config; it changes only by a press.
  const stored = useStateAtomValue<string>(
    null,
    `osHost:${p.spaceId}:${p.workspaceKey}`,
    '',
  )
  const chosen = stored.value
  const list: OSHostList = listed.error
    ? { state: 'failed', message: listed.error.message }
    : !keys || !watched.value || watched.value.reading
      ? { state: 'reading' }
      : stored.loading || !p.peerKnown
        ? { state: 'reading' }
        : { state: 'loaded', items: keys.map((k) => watched.value!.devices[k]) }
  const ready =
    list.state === 'loaded'
      ? list.items.find((d) => d.key === chosen && !d.problem)
      : undefined
  const link = useOSHostLink(
    p.worldState,
    p.space,
    ready,
    p.connector,
    p.spaceId,
  )

  const { setValue } = stored
  const choose = useCallback((key: string) => setValue(key), [setValue])
  const listRetry = listed.retry
  const linkRetry = link.retry
  const failed = list.state === 'failed'
  const retry = useCallback(
    () => (failed ? listRetry() : linkRetry()),
    [failed, listRetry, linkRetry],
  )
  return {
    status: hostStatus(list, chosen, link.link),
    devices: list.state === 'loaded' ? list.items : [],
    chosen,
    choose,
    retry,
  }
}

/**
 * useOSHostLink links a ready host: this client's own Device through the
 * Space it mounted, any other through the connector, whose child resource
 * is released when the host changes or the editor closes. A server release
 * links again. Answers for an older host never apply: the resource drops a
 * load whose dependencies changed.
 */
export function useOSHostLink(
  worldState: Resource<IWorldState>,
  space: OSHostTransport | null,
  host: OSHostDevice | undefined,
  connector: OSHostConnector,
  spaceId: string,
): { link: OSHostLink; retry: () => void } {
  const key = host?.key ?? ''
  const local = host?.local ?? false
  const peerId = host?.peerId ?? ''
  const res = useResource(
    worldState,
    async (world, signal, cleanup): Promise<OSHostTransport | null> => {
      if (!key) return null
      if (local) return space && !space.released ? space : null
      return cleanup(
        await connector(world, key, signal, spaceId, peerId, cleanup),
      )
    },
    [key, local, peerId, space, connector, spaceId],
  )
  const link: OSHostLink = !key
    ? { state: 'idle' }
    : res.error
      ? { state: 'refused', message: res.error.message }
      : res.value
        ? { state: 'linked', connection: res.value }
        : { state: 'connecting' }
  return { link, retry: res.retry }
}
