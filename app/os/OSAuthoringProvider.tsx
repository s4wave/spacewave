import { useMemo, type ReactNode } from 'react'

import {
  createOSAuthoringClient,
  type SpaceAuthoringTransport,
} from './os-authoring-client.js'
import { OSAuthoringContext } from './os-authoring-context.js'

/** OSAuthoringProviderProps binds a mounted Space into OSAuthoringContext. */
export interface OSAuthoringProviderProps {
  space: SpaceAuthoringTransport | null | undefined
  children: ReactNode
}

/**
 * OSAuthoringProvider exposes the mounted Space's authorized StarPC
 * WorkspaceAuthoringService through OSAuthoringContext without rendering DOM
 * nodes or issuing RPCs until an OS Editor opens.
 */
export function OSAuthoringProvider({
  space,
  children,
}: OSAuthoringProviderProps) {
  const released = space?.released ?? false
  const client = space?.client
  const service = useMemo(
    () =>
      client && !released
        ? createOSAuthoringClient({ client, released })
        : null,
    [client, released],
  )
  return (
    <OSAuthoringContext.Provider value={service}>
      {children}
    </OSAuthoringContext.Provider>
  )
}
