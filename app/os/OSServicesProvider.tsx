import { useMemo, type ReactNode } from 'react'

import { useResourceValue } from '@aptre/bldr-sdk/hooks/useResource.js'
import { SpaceContext } from '@s4wave/web/contexts/resource-contexts.js'

import { createOSBuildClient, OSBuildContext } from './os-build-context.js'
import {
  createOSSourcesClient,
  OSSourcesContext,
} from './os-sources-context.js'

/**
 * OSServicesProvider binds the mounted Space from SpaceContext into
 * OSBuildContext and OSSourcesContext. It renders no DOM and sends no RPC;
 * the OS Editor it wraps sends them for its saved OS Config.
 */
export function OSServicesProvider({ children }: { children: ReactNode }) {
  const space = useResourceValue(SpaceContext.useContext())
  const client = space?.client
  const released = space?.released ?? false
  const build = useMemo(
    () => (client ? createOSBuildClient({ client, released }) : null),
    [client, released],
  )
  const sources = useMemo(
    () => (client ? createOSSourcesClient({ client, released }) : null),
    [client, released],
  )
  return (
    <OSBuildContext value={build}>
      <OSSourcesContext value={sources}>{children}</OSSourcesContext>
    </OSBuildContext>
  )
}
