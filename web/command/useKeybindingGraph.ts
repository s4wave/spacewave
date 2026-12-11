import { useMemo } from 'react'
import type { CommandState } from '@s4wave/sdk/command/registry/registry.pb.js'

import {
  resolveKeybindings,
  type KeybindingGraph,
  type KeybindingResolverOptions,
} from './KeybindingResolver.js'
import type { KeybindingOverrideLayer } from './keybinding-overrides.js'
import { useLocalKeybindingOverrides } from './useLocalKeybindingOverrides.js'
import { useAccountKeybindingOverrides } from './useAccountKeybindingOverrides.js'

// useKeybindingGraph resolves the shortcuts in effect for this person: the
// built-in defaults, then their account's keymap, then this device's keymap,
// each replacing the one before for the commands it names. The device wins
// because it is the exception a person makes for one keyboard.
//
// A Space's keymap is stored but not read here: the dispatcher mounts once
// per window, outside any one Space, so no Space is in scope.
export function useKeybindingGraph(
  commands: CommandState[],
  opts: Omit<KeybindingResolverOptions, 'overrideLayers'>,
): KeybindingGraph {
  const includeInactive = opts.includeInactive
  const localOverrides = useLocalKeybindingOverrides(opts.surface)
  const accountOverrides = useAccountKeybindingOverrides(opts.surface)
  const platform = opts.platform
  const leaderCombo = opts.leaderCombo
  const overrideLayers = useMemo(
    () =>
      [accountOverrides.layer, localOverrides.layer].filter(
        (layer): layer is KeybindingOverrideLayer => Boolean(layer),
      ),
    [accountOverrides.layer, localOverrides.layer],
  )
  return useMemo(
    () =>
      resolveKeybindings(commands, {
        surface: opts.surface,
        platform,
        leaderCombo,
        overrideLayers,
        includeInactive,
      }),
    [
      commands,
      opts.surface,
      platform,
      leaderCombo,
      overrideLayers,
      includeInactive,
    ],
  )
}
