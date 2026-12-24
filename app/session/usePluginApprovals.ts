import { useCallback, useMemo } from 'react'
import { useWatchStateRpc } from '@aptre/bldr-react'

import { useResourceValue } from '@aptre/bldr-sdk/hooks/useResource.js'
import type { PluginApprovalState } from '@s4wave/sdk/plugin/approval/approval.pb.js'
import { WatchPluginApprovalsRequest } from '@s4wave/sdk/session/session.pb.js'
import { SessionContext } from '@s4wave/web/contexts/resource-contexts.js'

// PluginApprovals is what this device's person decided about plugin builds.
export interface PluginApprovals {
  // stateOf returns the decision about one build, undefined with none. It is
  // null until the decisions arrive.
  stateOf:
    | ((pluginId: string, root: string) => PluginApprovalState | undefined)
    | null
  // set records a decision about one build.
  set: (
    pluginId: string,
    root: string,
    state: PluginApprovalState,
  ) => Promise<void>
}

// usePluginApprovals streams the current Session's plugin decisions on this
// device and returns the setter that records a new one.
export function usePluginApprovals(): PluginApprovals {
  const session = useResourceValue(SessionContext.useContext())
  const decisions = useWatchStateRpc(
    useCallback(
      (_: WatchPluginApprovalsRequest, signal: AbortSignal) =>
        session?.watchPluginApprovals(signal) ?? null,
      [session],
    ),
    {},
    WatchPluginApprovalsRequest.equals,
  )
  const set = useCallback(
    async (pluginId: string, root: string, state: PluginApprovalState) => {
      if (!session) throw new Error('session is not ready')
      await session.setPluginApproval(pluginId, root, state)
    },
    [session],
  )
  return useMemo(
    () => ({
      stateOf:
        decisions &&
        ((pluginId, root) => decisions.get(pluginId)?.get(root)?.state),
      set,
    }),
    [decisions, set],
  )
}
