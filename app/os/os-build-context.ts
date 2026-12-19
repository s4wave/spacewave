import { createContext } from 'react'

import {
  OSBuildServiceClient,
  type OSBuildService,
} from '@go/github.com/s4wave/spacewave/os/build/service/service_srpc.pb.js'
import type { Space } from '@s4wave/sdk/space/space.js'

/**
 * OSBuildContext carries the mounted Space's OS build service client, which
 * plans, starts, watches and cancels build runs and reads and promotes their
 * verified outputs. Null means no Space is mounted: the OS Editor says Build
 * is not available and keeps the saved OS Config.
 */
export const OSBuildContext = createContext<OSBuildService | null>(null)

/** SpaceBuildTransport is the part of a mounted Space a build client needs. */
export type SpaceBuildTransport = Pick<Space, 'client' | 'released'>

/**
 * createOSBuildClient binds an OSBuildService client to the mounted Space's
 * authenticated resource client, or returns null with no live Space. It
 * sends no RPC.
 */
export function createOSBuildClient(
  space: SpaceBuildTransport | null | undefined,
): OSBuildService | null {
  if (!space || space.released || !space.client) return null
  return new OSBuildServiceClient(space.client)
}
