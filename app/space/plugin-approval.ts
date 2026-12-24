import type { PluginApprovals } from '@s4wave/app/session/usePluginApprovals.js'
import { PluginApprovalState } from '@s4wave/sdk/plugin/approval/approval.pb.js'
import { parseManifestRoot } from '@s4wave/sdk/plugin/approval/manifest-root.js'
import type { SpacePluginStatus } from '@s4wave/sdk/space/space.pb.js'

// PendingApproval is a plugin build that runs on this device only once its
// person allows it.
export interface PendingApproval {
  // root names the build in a decision.
  root: string
  // rev is the build's revision.
  rev: bigint
  // refused reports that the person already declined it or turned it off.
  refused: boolean
}

// pendingApproval returns the build of plugin that waits for this device's
// person, or null when none does. It is null until the decisions arrive, and
// between an approval and the build's start.
export function pendingApproval(
  plugin: SpacePluginStatus,
  stateOf: PluginApprovals['stateOf'],
): PendingApproval | null {
  // Read the waiting build.
  const swap = plugin.swap?.state
  if (swap?.case !== 'awaitingApproval' || !stateOf) return null
  const root = parseManifestRoot(swap.value.candidateManifestRef ?? '')
  if (!root) return null

  // Leave out a build the person just allowed.
  const state = stateOf(plugin.pluginId ?? '', root)
  if (state === PluginApprovalState.PluginApprovalState_ALLOWED) return null
  return {
    root,
    rev: swap.value.candidateManifestRev ?? 0n,
    refused: !!state,
  }
}
