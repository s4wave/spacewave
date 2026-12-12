import { useMemo, type ReactNode } from 'react'
import type { WatchOrganizationsResponse } from '@s4wave/sdk/provider/spacewave/spacewave.pb.js'

import {
  SpacewaveOrgListReactContext,
  type SpacewaveOrgListContextValue,
} from './spacewave-org-list-context.js'

export type { SpacewaveOrgListContextValue } from './spacewave-org-list-context.js'

// SpacewaveOrgListProvider supplies the organization list to session children.
export function SpacewaveOrgListProvider({
  response,
  loading,
  children,
}: {
  response: WatchOrganizationsResponse | null
  loading: boolean
  children?: ReactNode
}) {
  const value: SpacewaveOrgListContextValue = useMemo(
    () => ({
      organizations: response?.organizations ?? [],
      loading: loading && !response,
    }),
    [response, loading],
  )

  return (
    <SpacewaveOrgListReactContext.Provider value={value}>
      {children}
    </SpacewaveOrgListReactContext.Provider>
  )
}
