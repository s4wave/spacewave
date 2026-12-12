import { createContext, use } from 'react'

import type { Resource } from '@aptre/bldr-sdk/hooks/useResource.js'
import type { Account } from '@s4wave/sdk/account/account.js'
import type {
  WatchAccountInfoResponse,
  WatchAuthMethodsResponse,
  WatchEntityKeypairsResponse,
} from '@s4wave/sdk/account/account.pb.js'

export interface AccountDashboardState {
  account: Resource<Account>
  accountInfo: Resource<WatchAccountInfoResponse>
  authMethods: Resource<WatchAuthMethodsResponse>
  entityKeypairs: Resource<WatchEntityKeypairsResponse>
}

export const AccountDashboardStateContext =
  createContext<AccountDashboardState | null>(null)

// useAccountDashboardState returns shared dashboard watches for an account.
export function useAccountDashboardState(
  account: Resource<Account> | null | undefined,
): AccountDashboardState | null {
  const state = use(AccountDashboardStateContext)
  if (!account || state?.account !== account) {
    return null
  }
  return state
}
