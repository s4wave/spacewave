import { use, useCallback, useMemo } from 'react'

import { useWatchStateRpc } from '@aptre/bldr-react'
import type { Resource } from '@aptre/bldr-sdk/hooks/useResource.js'
import { useStreamingResource } from '@aptre/bldr-sdk/hooks/useStreamingResource.js'
import type { OSBuildService } from '@go/github.com/s4wave/spacewave/os/build/service/service_srpc.pb.js'
import {
  useSharedObjectBodyMount,
  useSharedObjectMount,
  useSpaceMount,
  useSpaceWorldMount,
} from '@s4wave/app/hooks/useSharedMounts.js'
import { canDeleteSpaceObject } from '@s4wave/app/space/permissions.js'
import {
  SpaceSharingState,
  WatchSpaceSharingStateRequest,
} from '@s4wave/sdk/space/space.pb.js'
import type { IWorldState } from '@s4wave/sdk/world/world-state.js'
import { SessionContext } from '@s4wave/web/contexts/SessionContext.js'
import { useSessionInfo } from '@s4wave/web/hooks/useSessionInfo.js'

import { watchDevices } from '../scene/worker-devices.js'
import type { ParentAccess } from './build-run-record.js'
import { createOSBuildClient } from './os-build-context.js'
import {
  hostStatus,
  osHostDevice,
  type OSHostList,
  type OSHostStatus,
  type OSHostTransport,
} from './os-host.js'
import { OSHostConnectorContext } from './os-host-context.js'
import { useOSHostLink } from './useOSHost.js'

/** ParentBuild is the OS Config's Space as the build run viewer reaches it. */
export interface ParentBuild {
  // service is the OS build service of the host that ran the build, null
  // until that host is linked.
  service: OSBuildService | null
  // host is the run's host as the viewer reaches it.
  host: OSHostStatus
  access: ParentAccess
  // problem says why the Space could not be reached, when access is none.
  problem?: string
}

/**
 * useParentBuild reaches the OS Config's Space a run record names, through
 * the Session's shared mounts, so a tab that has that Space open shares its
 * mount. Runs live on the host that ran them, so it links that record's
 * host, deviceKey, and never another: no picker, no fallback. It returns
 * that host's OS build service and what the Space's sharing lets this
 * person do there. An empty spaceId mounts nothing. Cost: one SharedObject,
 * body and World mount shared per Space, one sharing watch, one Device
 * availability watch and one host link.
 */
export function useParentBuild(
  spaceId: string,
  deviceKey: string,
): ParentBuild {
  const sessionRes = SessionContext.useContext()
  const soRes = useSharedObjectMount(sessionRes, spaceId)
  const bodyRes = useSharedObjectBodyMount(soRes)
  const spaceRes = useSpaceMount(bodyRes)
  const worldRes = useSpaceWorldMount(spaceRes)
  const space = spaceRes.value
  const info = useSessionInfo(sessionRes.value)
  const host = useRecordHost(worldRes, space, deviceKey, info, spaceId)

  const sharing = useWatchStateRpc(
    useCallback(
      (req: WatchSpaceSharingStateRequest, signal: AbortSignal) =>
        space?.watchSpaceSharingState(req, signal) ?? null,
      [space],
    ),
    {},
    WatchSpaceSharingStateRequest.equals,
    SpaceSharingState.equals,
  )

  const conn = host.kind === 'ready' ? host.connection : null
  const service = useMemo(() => createOSBuildClient(conn), [conn])
  const reach = reachParent({
    spaceId,
    error: soRes.error ?? bodyRes.error ?? spaceRes.error,
    // A loaded Session with no such SharedObject is a Space this person is
    // not in.
    absent: !soRes.loading && !!sessionRes.value && !soRes.value,
    host,
    known: !!sharing && !!info.providerId,
    role: sharing?.viewerRole,
    providerId: info.providerId,
  })
  return { service: reach.access === 'none' ? null : service, host, ...reach }
}

/**
 * useRecordHost watches the one Device a run record names and links it
 * while it is ready, as OSHostStatus. The peer read decides whether that
 * Device is this client's own.
 */
function useRecordHost(
  worldRes: Resource<IWorldState>,
  space: OSHostTransport | null | undefined,
  deviceKey: string,
  peer: { peerId: string; loading: boolean },
  spaceId: string,
): OSHostStatus {
  const { peerId } = peer
  const watched = useStreamingResource(
    worldRes,
    (world, signal) =>
      watchDevices(world, deviceKey ? [deviceKey] : [], signal, (key, a) =>
        osHostDevice(key, a, peerId, spaceId),
      ),
    [deviceKey, peerId, spaceId],
  )
  const reading = !watched.value || peer.loading || watched.value.reading
  const device = reading ? undefined : watched.value?.devices[deviceKey]
  const ready = device && !device.problem ? device : undefined
  const { link } = useOSHostLink(
    worldRes,
    space ?? null,
    ready,
    use(OSHostConnectorContext),
    spaceId,
  )
  const list: OSHostList = watched.error
    ? { state: 'failed', message: watched.error.message }
    : reading
      ? { state: 'reading' }
      : { state: 'loaded', items: device ? [device] : [] }
  return hostStatus(list, deviceKey, link)
}

/** ParentReach is what reachParent reads to decide the viewer's access. */
interface ParentReach {
  spaceId: string
  error: Error | null | undefined
  absent: boolean
  host: OSHostStatus
  // known is whether the sharing state and the provider have been read;
  // role is the viewer's Space role from them.
  known: boolean
  role: SpaceSharingState['viewerRole']
  providerId: string
}

// reachParent decides what this person can do with the run: nothing
// without the Space, pending while its host is read or linked, and
// otherwise their Space role. A host that is gone, unavailable or refused
// leaves the run unreachable, as host says.
function reachParent(r: ParentReach): Pick<ParentBuild, 'access' | 'problem'> {
  if (!r.spaceId) return { access: 'none' }
  if (r.error) return { access: 'none', problem: r.error.message }
  if (r.absent) return { access: 'none', problem: 'you are not in that Space' }
  if (r.host.kind === 'reading' || r.host.kind === 'connecting')
    return { access: 'pending' }
  if (!r.known) return { access: 'pending' }
  return {
    access: canDeleteSpaceObject(r.providerId, r.role) ? 'writer' : 'reader',
  }
}
