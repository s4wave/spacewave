import {
  SpacePluginLifecycleState,
  type SpacePluginStatus,
} from '@s4wave/sdk/space/space.pb.js'
import { cn } from '@s4wave/web/style/utils.js'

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
function pluginLifecycleState(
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

// WAITING_TONE is a state on its way somewhere or with nothing to say.
const WAITING_TONE = 'bg-foreground/5 text-foreground-alt'

// SETTLED_TONE is the ordinary running state. It stays neutral at full
// strength, so color on a row always means the plugin needs attention.
const SETTLED_TONE = 'bg-foreground/5 text-foreground'

// lifecycleTones colors a state from the status tokens: a retry is a warning
// and a failure is destructive.
const lifecycleTones = {
  [SpacePluginLifecycleState.SpacePluginLifecycleState_CONFIGURED]:
    WAITING_TONE,
  [SpacePluginLifecycleState.SpacePluginLifecycleState_LOADING]: WAITING_TONE,
  [SpacePluginLifecycleState.SpacePluginLifecycleState_LOADED]: SETTLED_TONE,
  [SpacePluginLifecycleState.SpacePluginLifecycleState_FAILED]:
    'bg-destructive/10 text-destructive',
  [SpacePluginLifecycleState.SpacePluginLifecycleState_RETRYING]:
    'bg-warning/10 text-warning',
  [SpacePluginLifecycleState.SpacePluginLifecycleState_REMOVED]: WAITING_TONE,
  [SpacePluginLifecycleState.SpacePluginLifecycleState_UPGRADED]: SETTLED_TONE,
  [SpacePluginLifecycleState.SpacePluginLifecycleState_UNKNOWN]: WAITING_TONE,
} satisfies Record<SpacePluginLifecycleState, string>

// PluginLifecycleBadge is a plugin's lifecycle state as a status chip. Every
// state takes the same width with its label centered, so the chips and the
// controls beside them line up down a list of plugins.
export function PluginLifecycleBadge({
  plugin,
}: {
  plugin: SpacePluginStatus
}) {
  const state = pluginLifecycleState(plugin)
  return (
    <span
      className={cn(
        'inline-flex min-w-20 shrink-0 justify-center rounded-full px-2 py-0.5 text-xs select-none',
        lifecycleTones[state] ?? WAITING_TONE,
      )}
    >
      {pluginLifecycleLabels[state] ?? 'Unknown'}
    </span>
  )
}
