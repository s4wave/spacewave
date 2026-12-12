import {
  SpacePluginLifecycleState,
  type SpacePluginStatus,
} from '@s4wave/sdk/space/space.pb.js'

export const pluginLifecycleLabels = {
  [SpacePluginLifecycleState.SpacePluginLifecycleState_CONFIGURED]:
    'Configured',
  [SpacePluginLifecycleState.SpacePluginLifecycleState_LOADING]: 'Loading',
  [SpacePluginLifecycleState.SpacePluginLifecycleState_LOADED]: 'Loaded',
  [SpacePluginLifecycleState.SpacePluginLifecycleState_FAILED]: 'Failed',
  [SpacePluginLifecycleState.SpacePluginLifecycleState_RETRYING]: 'Retrying',
  [SpacePluginLifecycleState.SpacePluginLifecycleState_REMOVED]: 'Removed',
  [SpacePluginLifecycleState.SpacePluginLifecycleState_UPGRADED]: 'Upgraded',
  [SpacePluginLifecycleState.SpacePluginLifecycleState_UNKNOWN]: 'Unknown',
} satisfies Record<SpacePluginLifecycleState, string>

// pluginLifecycleState is the plugin's lifecycle state. A status from before
// the state field existed reports only whether the plugin loaded.
export function pluginLifecycleState(
  plugin: SpacePluginStatus,
): SpacePluginLifecycleState {
  return (
    plugin.state ??
    (plugin.loaded
      ? SpacePluginLifecycleState.SpacePluginLifecycleState_LOADED
      : SpacePluginLifecycleState.SpacePluginLifecycleState_LOADING)
  )
}

export function pluginLifecycleLabel(plugin: SpacePluginStatus): string {
  return pluginLifecycleLabels[pluginLifecycleState(plugin)] ?? 'Unknown'
}
