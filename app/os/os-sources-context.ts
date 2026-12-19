import { createContext } from 'react'

import {
  OSSourcesServiceClient,
  type OSSourcesService,
} from '@go/github.com/s4wave/spacewave/os/sources/service/service_srpc.pb.js'

import type { SpaceBuildTransport } from './os-build-context.js'

/**
 * OSSourcesContext carries the mounted Space's OS sources service client,
 * which inspects, previews and saves the base root and kernel providers of
 * a Spacewave OS Config. Null means no Space is mounted: Setup says the
 * providers cannot change and keeps the saved selection.
 */
export const OSSourcesContext = createContext<OSSourcesService | null>(null)

/**
 * createOSSourcesClient binds an OSSourcesService client to the mounted
 * Space's authenticated resource client, or returns null with no live
 * Space. It sends no RPC.
 */
export function createOSSourcesClient(
  space: SpaceBuildTransport | null | undefined,
): OSSourcesService | null {
  if (!space || space.released || !space.client) return null
  return new OSSourcesServiceClient(space.client)
}
