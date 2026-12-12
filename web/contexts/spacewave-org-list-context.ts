import { createContext, use } from 'react'
import type { OrganizationInfo } from '@s4wave/sdk/provider/spacewave/spacewave.pb.js'

import { SpacewaveOrgListProvider } from './SpacewaveOrgListContext.js'

export interface SpacewaveOrgListContextValue {
  // organizations is the current org list, or empty if not yet loaded.
  organizations: OrganizationInfo[]
  // loading indicates the org list has not been loaded yet.
  loading: boolean
}

// SpacewaveOrgListReactContext holds the active organization list context value.
export const SpacewaveOrgListReactContext =
  createContext<SpacewaveOrgListContextValue | null>(null)

function useSpacewaveOrgListContext(): SpacewaveOrgListContextValue {
  const context = use(SpacewaveOrgListReactContext)
  if (!context) {
    throw new Error(
      'SpacewaveOrgList context not found. Wrap component in SpacewaveOrgListContext.Provider.',
    )
  }
  return context
}

function useSpacewaveOrgListContextSafe(): SpacewaveOrgListContextValue | null {
  return use(SpacewaveOrgListReactContext)
}

// SpacewaveOrgListContext provides the org list to spacewave session children.
export const SpacewaveOrgListContext = {
  Provider: SpacewaveOrgListProvider,
  useContext: useSpacewaveOrgListContext,
  useContextSafe: useSpacewaveOrgListContextSafe,
}
