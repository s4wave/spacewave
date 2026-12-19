import { useCallback, useMemo } from 'react'

import { useWatchStateRpc } from '@aptre/bldr-react'
import type { OSBuildService } from '@go/github.com/s4wave/spacewave/os/build/service/service_srpc.pb.js'
import {
  useSharedObjectBodyMount,
  useSharedObjectMount,
  useSpaceMount,
} from '@s4wave/app/hooks/useSharedMounts.js'
import { canDeleteSpaceObject } from '@s4wave/app/space/permissions.js'
import {
  SpaceSharingState,
  WatchSpaceSharingStateRequest,
} from '@s4wave/sdk/space/space.pb.js'
import { SessionContext } from '@s4wave/web/contexts/SessionContext.js'
import { useSessionInfo } from '@s4wave/web/hooks/useSessionInfo.js'

import type { ParentAccess } from './build-run-record.js'
import { createOSBuildClient } from './os-build-context.js'

/** ParentBuild is the OS Config's Space as the build run viewer reaches it. */
export interface ParentBuild {
  // service is that Space's OS build service, null until it is mounted.
  service: OSBuildService | null
  access: ParentAccess
  // problem says why the Space could not be reached, when access is none.
  problem?: string
}

/**
 * useParentBuild reaches the OS Config's Space a run record names, through
 * the Session's shared mounts, so a tab that has that Space open shares its
 * mount. It returns that Space's OS build service and what its sharing
 * lets this person do there. An empty spaceId mounts nothing. Cost: one
 * SharedObject and body mount shared per Space, and one sharing watch.
 */
export function useParentBuild(spaceId: string): ParentBuild {
  const sessionRes = SessionContext.useContext()
  const soRes = useSharedObjectMount(sessionRes, spaceId)
  const bodyRes = useSharedObjectBodyMount(soRes)
  const spaceRes = useSpaceMount(bodyRes)
  const space = spaceRes.value
  const { providerId } = useSessionInfo(sessionRes.value)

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

  const client = space?.client
  const released = space?.released ?? false
  const service = useMemo(
    () => (client ? createOSBuildClient({ client, released }) : null),
    [client, released],
  )

  const err = soRes.error ?? bodyRes.error ?? spaceRes.error
  if (!spaceId) return { service: null, access: 'none' }
  if (err) return { service: null, access: 'none', problem: err.message }
  // A loaded Session with no such SharedObject is a Space this person is
  // not in.
  if (!soRes.loading && sessionRes.value && !soRes.value)
    return {
      service: null,
      access: 'none',
      problem: 'you are not in that Space',
    }
  if (!service || !sharing || !providerId) return { service, access: 'pending' }
  const writer = canDeleteSpaceObject(providerId, sharing.viewerRole)
  return { service, access: writer ? 'writer' : 'reader' }
}
