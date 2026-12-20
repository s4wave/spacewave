import { use, useMemo, type ReactNode } from 'react'

import {
  useResourceValue,
  type Resource,
} from '@aptre/bldr-sdk/hooks/useResource.js'
import type { IWorldState } from '@s4wave/sdk/world/world-state.js'
import { SpaceContainerContext } from '@s4wave/web/contexts/space-container-context.js'
import { SessionContext } from '@s4wave/web/contexts/SessionContext.js'
import { SpaceContext } from '@s4wave/web/contexts/resource-contexts.js'
import { useSessionInfo } from '@s4wave/web/hooks/useSessionInfo.js'

import { createOSAuthoringClient } from './os-authoring-client.js'
import { OSAuthoringContext } from './os-authoring-context.js'
import { createOSBuildClient, OSBuildContext } from './os-build-context.js'
import { OSHostConnectorContext, OSHostContext } from './os-host-context.js'
import {
  createOSSourcesClient,
  OSSourcesContext,
} from './os-sources-context.js'
import { useOSHost } from './useOSHost.js'

/** OSHostProviderProps scopes the host choice to one OS Config. */
export interface OSHostProviderProps {
  workspaceKey: string
  worldState: Resource<IWorldState>
  children: ReactNode
}

/**
 * OSHostProvider binds the authoring, sources and build clients of one OS
 * Config to the one host chosen for it, and offers that choice through
 * OSHostContext. All three clients follow the same link: none exists until
 * a chosen host is linked, so no draft, source read or build press reaches
 * a host nobody chose. It renders no DOM.
 */
export function OSHostProvider(p: OSHostProviderProps) {
  const space = useResourceValue(SpaceContext.useContext())
  const session = useResourceValue(SessionContext.useContext())
  const info = useSessionInfo(session)
  const host = useOSHost({
    workspaceKey: p.workspaceKey,
    spaceId: SpaceContainerContext.useContext().spaceId,
    worldState: p.worldState,
    space: space ?? null,
    localPeer: info.peerId,
    peerKnown: !info.loading,
    connector: use(OSHostConnectorContext),
  })

  // One link feeds every client; another host makes new ones.
  const conn = host.status.kind === 'ready' ? host.status.connection : null
  const clients = useMemo(
    () => ({
      authoring: createOSAuthoringClient(conn),
      build: createOSBuildClient(conn),
      sources: createOSSourcesClient(conn),
    }),
    [conn],
  )
  return (
    <OSHostContext value={host}>
      <OSAuthoringContext value={clients.authoring}>
        <OSSourcesContext value={clients.sources}>
          <OSBuildContext value={clients.build}>{p.children}</OSBuildContext>
        </OSSourcesContext>
      </OSAuthoringContext>
    </OSHostContext>
  )
}
