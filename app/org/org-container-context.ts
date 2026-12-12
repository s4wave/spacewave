import { createContext, use } from 'react'
import type {
  OrgSpaceInfo,
  WatchOrganizationStateResponse,
} from '@s4wave/sdk/provider/spacewave/spacewave.pb.js'

// OrgContainerState holds the watched organization state provided to children.
export interface OrgContainerState {
  orgId: string
  orgState: WatchOrganizationStateResponse | null
  orgName: string
  degraded: boolean
  isOwner: boolean
  spaces: OrgSpaceInfo[]
  billingAccountId: string
}

export const OrgContainerContext = createContext<OrgContainerState | null>(null)

// useOrgContainerState returns the org state from the nearest OrgContainer.
export function useOrgContainerState(): OrgContainerState {
  const ctx = use(OrgContainerContext)
  if (!ctx)
    throw new Error('useOrgContainerState must be used inside OrgContainer')
  return ctx
}
