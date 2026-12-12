import { useMemo } from 'react'

import { useStreamingResource } from '@aptre/bldr-sdk/hooks/useStreamingResource.js'
import type { Resource } from '@aptre/bldr-sdk/hooks/useResource.js'
import type { Account } from '@s4wave/sdk/account/account.js'

import { AccountDashboardStateContext } from './account-dashboard-state-context.js'

export type { AccountDashboardState } from './account-dashboard-state-context.js'

export interface AccountDashboardStateProviderProps {
  account: Resource<Account>
  children: React.ReactNode
}

// AccountDashboardStateProvider owns shared account dashboard watch streams.
export function AccountDashboardStateProvider({
  account,
  children,
}: AccountDashboardStateProviderProps) {
  const accountInfo = useStreamingResource(
    account,
    (acc, signal) => acc.watchAccountInfo({}, signal),
    [],
  )
  const authMethods = useStreamingResource(
    account,
    (acc, signal) => acc.watchAuthMethods({}, signal),
    [],
  )
  const entityKeypairs = useStreamingResource(
    account,
    (acc, signal) => acc.watchEntityKeypairs({}, signal),
    [],
  )

  const value = useMemo(
    () => ({
      account,
      accountInfo,
      authMethods,
      entityKeypairs,
    }),
    [account, accountInfo, authMethods, entityKeypairs],
  )

  return (
    <AccountDashboardStateContext.Provider value={value}>
      {children}
    </AccountDashboardStateContext.Provider>
  )
}
