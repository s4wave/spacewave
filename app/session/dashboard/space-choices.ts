import { useCallback, useMemo } from 'react'
import { useWatchStateRpc } from '@aptre/bldr-react'

import type { Session } from '@s4wave/sdk/session/session.js'
import {
  WatchResourcesListRequest,
  WatchResourcesListResponse,
} from '@s4wave/sdk/session/session.pb.js'

export interface SpaceChoice {
  id: string
  name: string
  // hasName is true when the space advertises a user-visible display name.
  hasName: boolean
}

// useSpaceChoices watches the session's spaces while the dialog is open.
// loading is true until the first list arrives.
export function useSpaceChoices(open: boolean, session: Session | null) {
  const resourcesList = useWatchStateRpc(
    useCallback(
      (req: WatchResourcesListRequest, signal: AbortSignal) =>
        open && session ? session.watchResourcesList(req, signal) : null,
      [open, session],
    ),
    {},
    WatchResourcesListRequest.equals,
    WatchResourcesListResponse.equals,
  )

  const choices = useMemo<SpaceChoice[]>(() => {
    const entries = resourcesList?.spacesList ?? []
    return entries.flatMap((entry): SpaceChoice[] => {
      const id = entry.entry?.ref?.providerResourceRef?.id ?? ''
      if (!id) return []
      const name = entry.spaceMeta?.name?.trim() ?? ''
      return [{ id, name: name || id, hasName: name.length > 0 }]
    })
  }, [resourcesList])

  return { choices, loading: !resourcesList }
}
