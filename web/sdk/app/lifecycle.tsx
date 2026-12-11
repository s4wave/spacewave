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

// PluginStatusTone is what a plugin's status asks of the reader. Waiting is on
// its way somewhere or has nothing to say. Settled is the ordinary running
// state. Warning and failed need attention.
export type PluginStatusTone = 'waiting' | 'settled' | 'warning' | 'failed'

// statusTones colors a tone from the status tokens. The ordinary states stay
// neutral, so color on a row always means the plugin needs attention.
const statusTones = {
  waiting: 'bg-foreground/5 text-foreground-alt',
  settled: 'bg-foreground/5 text-foreground',
  warning: 'bg-warning/10 text-warning',
  failed: 'bg-destructive/10 text-destructive',
} satisfies Record<PluginStatusTone, string>

// lifecycleTones gives each lifecycle state its tone: a retry is a warning and
// a failure is failed.
const lifecycleTones = {
  [SpacePluginLifecycleState.SpacePluginLifecycleState_CONFIGURED]: 'waiting',
  [SpacePluginLifecycleState.SpacePluginLifecycleState_LOADING]: 'waiting',
  [SpacePluginLifecycleState.SpacePluginLifecycleState_LOADED]: 'settled',
  [SpacePluginLifecycleState.SpacePluginLifecycleState_FAILED]: 'failed',
  [SpacePluginLifecycleState.SpacePluginLifecycleState_RETRYING]: 'warning',
  [SpacePluginLifecycleState.SpacePluginLifecycleState_REMOVED]: 'waiting',
  [SpacePluginLifecycleState.SpacePluginLifecycleState_UPGRADED]: 'settled',
  [SpacePluginLifecycleState.SpacePluginLifecycleState_UNKNOWN]: 'waiting',
} satisfies Record<SpacePluginLifecycleState, PluginStatusTone>

// PluginStatusChip is one status of a plugin as a chip. Every chip takes the
// same width with its label centered, so the chips and the controls beside
// them line up down a list of plugins.
export function PluginStatusChip({
  tone,
  children,
}: {
  tone: PluginStatusTone
  children: string
}) {
  return (
    <span
      className={cn(
        'inline-flex min-w-20 shrink-0 justify-center rounded-full px-2 py-0.5 text-xs select-none',
        statusTones[tone],
      )}
    >
      {children}
    </span>
  )
}

// PluginLifecycleBadge is a plugin's lifecycle state as a status chip.
export function PluginLifecycleBadge({
  plugin,
}: {
  plugin: SpacePluginStatus
}) {
  const state = pluginLifecycleState(plugin)
  return (
    <PluginStatusChip tone={lifecycleTones[state] ?? 'waiting'}>
      {pluginLifecycleLabels[state] ?? 'Unknown'}
    </PluginStatusChip>
  )
}
