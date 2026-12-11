import {
  CommandFocusContext,
  CommandSurface,
  type CommandBinding,
} from '@s4wave/sdk/command/command.pb.js'
import type { CommandState } from '@s4wave/sdk/command/registry/registry.pb.js'

import { normalizeKeyCombo, type KeybindingPlatform } from './key-combo.js'
import {
  normalizeKeybindingOverrideSet,
  setCommandBindingsOverride,
  setKeybindingCommandOverride,
  type KeybindingOverrideSet,
  type KeybindingOverrideSettings,
} from './keybinding-overrides.js'
import type {
  KeybindingConflict,
  KeybindingGraph,
  ResolvedCommandBinding,
} from './KeybindingResolver.js'

// A person's shortcuts live in two keymaps they own. The account keymap
// follows them to every device. The device keymap is the exception they make
// for one keyboard, and it wins on that device.
//
// Invariant: an edit writes whole commands. For each command it names, the
// store ends up holding that command's complete list of keys (an override
// with replaceBindings set), or nothing, which means the built-in default.
// No edit writes the partial forms (disabled, clearedBindingIds), so a
// command's keys never depend on two stores at once.
export interface Keymap {
  account: KeybindingOverrideSet
  device: KeybindingOverrideSet
}

export type KeymapStore = 'account' | 'device'

export type KeymapEditKind =
  | 'set'
  | 'take'
  | 'both'
  | 'remove'
  | 'reset'
  | 'resetAll'
  | 'settings'

// KeymapEdit is one change the person asked for, in a form that can be
// applied again to a newer keymap: a retry after another device changed the
// account applies the same edit to what the account holds now.
export interface KeymapEdit {
  kind: KeymapEditKind
  // bindings maps each command the edit touches to the full list of keys it
  // holds afterward, or null to return it to its built-in default.
  bindings: Record<string, CommandBinding[] | null>
  // settings replaces the key sequence settings. resetAll clears them.
  settings?: KeybindingOverrideSettings
}

// editTarget is the store the next edit writes: the account when it accepts
// writes, unless the person asked to keep the change on this device.
export function editTarget(
  accountWritable: boolean,
  deviceOnly: boolean,
): KeymapStore {
  return accountWritable && !deviceOnly ? 'account' : 'device'
}

// editWritesAccount reports whether applying an edit changes the account
// keymap: every edit aimed at it, and a reset of keys the account holds.
export function editWritesAccount(
  keymap: Keymap,
  edit: KeymapEdit,
  target: KeymapStore,
  accountWritable: boolean,
): boolean {
  if (!accountWritable) return false
  if (target === 'account') return true
  if (edit.kind === 'resetAll') {
    return (
      Object.keys(keymap.account.overrides).length > 0 ||
      Object.keys(keymap.account.settings).length > 0
    )
  }
  return Object.entries(edit.bindings).some(
    ([commandId, bindings]) =>
      bindings === null && Boolean(keymap.account.overrides[commandId]),
  )
}

/**
 * applyKeymapEdit returns the keymap after an edit.
 *
 * A list of keys goes to the target store. Saving a command to the account
 * also removes its device exception, or the exception would keep hiding the
 * keys just saved. Returning a command to its default removes it from the
 * device and, when the account accepts writes, from the account.
 */
export function applyKeymapEdit(
  keymap: Keymap,
  edit: KeymapEdit,
  target: KeymapStore,
  accountWritable: boolean,
): Keymap {
  let account = normalizeKeybindingOverrideSet(keymap.account)
  let device = normalizeKeybindingOverrideSet(keymap.device)
  for (const [commandId, bindings] of Object.entries(edit.bindings)) {
    if (bindings === null) {
      device = setKeybindingCommandOverride(device, commandId, null)
      if (accountWritable) {
        account = setKeybindingCommandOverride(account, commandId, null)
      }
      continue
    }
    if (target === 'account') {
      account = setCommandBindingsOverride(account, commandId, bindings)
      device = setKeybindingCommandOverride(device, commandId, null)
      continue
    }
    device = setCommandBindingsOverride(device, commandId, bindings)
  }
  if (edit.kind === 'resetAll') {
    device = { ...device, settings: {} }
    if (accountWritable) account = { ...account, settings: {} }
  }
  if (edit.kind === 'settings' && edit.settings) {
    if (target === 'account') {
      account = { ...account, settings: edit.settings }
      device = { ...device, settings: {} }
    } else {
      device = { ...device, settings: edit.settings }
    }
  }
  return { account, device }
}

// editForDevice rewrites an edit the account refused so it can be kept on
// this device alone. A command the edit returned to its default, and whose
// keys the account still holds, gets its default keys written out as a device
// exception: removing nothing would leave the account's keys in effect.
export function editForDevice(
  keymap: Keymap,
  edit: KeymapEdit,
  defaults: (commandId: string) => CommandBinding[],
): KeymapEdit {
  const bindings: Record<string, CommandBinding[] | null> = {}
  const commandIds =
    edit.kind === 'resetAll'
      ? new Set([
          ...Object.keys(edit.bindings),
          ...Object.keys(keymap.account.overrides),
        ])
      : new Set(Object.keys(edit.bindings))
  for (const commandId of commandIds) {
    const next = edit.bindings[commandId] ?? null
    bindings[commandId] =
      next === null && keymap.account.overrides[commandId]
        ? defaults(commandId).map((binding) => storedBinding(binding))
        : next
  }
  return { ...edit, bindings }
}

export type ShortcutSource = 'default' | 'account' | 'device'

// ShortcutRow is one command as the shortcuts tab lists it.
export interface ShortcutRow {
  commandId: string
  label: string
  description: string
  // group is the menu the command lives in, or "Other commands".
  group: string
  state: CommandState
  // bindings are the command's keys in effect, including shadowed ones.
  bindings: ResolvedCommandBinding[]
  // source is the store that holds the command's keys.
  source: ShortcutSource
  // changed is set when the person's keymaps hold this command.
  changed: boolean
  // canReset is set when a store this person can write holds the keys.
  canReset: boolean
  // conflicts are the keys this command ties on with another command.
  conflicts: KeybindingConflict[]
}

const menuGroups = ['File', 'Edit', 'View', 'Go', 'Tools', 'Help']
export const otherGroup = 'Other commands'

// shortcutGroups is the order groups are listed in.
export const shortcutGroups = [...menuGroups, otherGroup]

function commandGroup(menuPath: string | undefined): string {
  const top = (menuPath ?? '').split('/')[0]
  return menuGroups.includes(top) ? top : otherGroup
}

// buildShortcutRows lists every registered command with its keys in effect.
// graph must be resolved with includeInactive so commands that are not
// usable right now are still listed.
export function buildShortcutRows(
  commands: readonly CommandState[],
  graph: KeybindingGraph,
  keymap: Keymap,
  accountWritable: boolean,
): ShortcutRow[] {
  const rows: ShortcutRow[] = []
  for (const state of commands) {
    const command = state.command
    const commandId = command?.commandId
    if (!command || !commandId) continue
    const source: ShortcutSource = keymap.device.overrides[commandId]
      ? 'device'
      : keymap.account.overrides[commandId]
        ? 'account'
        : 'default'
    rows.push({
      commandId,
      label: command.label || commandId,
      description: command.description ?? '',
      group: commandGroup(command.menuPath),
      state,
      bindings: graph.bindingsByCommandId.get(commandId) ?? [],
      source,
      changed: source !== 'default',
      canReset:
        source === 'device' || (source === 'account' && accountWritable),
      conflicts: graph.conflicts.filter((conflict) =>
        conflict.bindings.some((binding) => binding.commandId === commandId),
      ),
    })
  }
  return rows.sort(
    (a, b) =>
      shortcutGroups.indexOf(a.group) - shortcutGroups.indexOf(b.group) ||
      a.label.localeCompare(b.label),
  )
}

// bindingSteps returns a stored binding's steps: one for a combo, several
// for a key sequence.
export function bindingSteps(binding: CommandBinding): string[] {
  if (binding.binding?.case === 'sequence') {
    return binding.binding.value.steps ?? []
  }
  if (binding.binding?.case === 'combo') {
    return binding.binding.value.combo ? [binding.binding.value.combo] : []
  }
  return []
}

function bindingContext(binding: CommandBinding): CommandFocusContext {
  return binding.when == null ||
    binding.when === CommandFocusContext.UNSPECIFIED
    ? CommandFocusContext.GLOBAL
    : binding.when
}

// bindingKey identifies what a binding answers to: its place and its keys in
// lookup form. Two bindings with one key contest each other.
export function bindingKey(
  binding: CommandBinding,
  leaderCombo: string,
  platform: KeybindingPlatform,
): string {
  const steps = bindingSteps(binding).map((step) =>
    normalizeKeyCombo(step === 'Leader' ? leaderCombo : step, platform),
  )
  return `${bindingContext(binding)}:${binding.binding?.case}:${steps.join(' ')}`
}

function bindingStorageId(steps: readonly string[]): string {
  return `key-${steps.join('-')}`.replace(/[^a-z0-9._:-]+/gi, '_')
}

// storedBinding returns a binding in the form an override stores: with the
// id the account's merge requires and the web surface.
export function storedBinding(binding: CommandBinding): CommandBinding {
  return {
    ...binding,
    id: binding.id || bindingStorageId(bindingSteps(binding)),
    surface: binding.surface ?? CommandSurface.WEB,
  }
}

/**
 * recordedBinding builds the binding for keys the person just recorded.
 *
 * It works in the same place as the binding it replaces, else in the place
 * the command's first default works, else anywhere. A shortcut recorded for
 * a canvas command stays a canvas shortcut.
 */
export function recordedBinding(
  row: ShortcutRow,
  steps: string[],
  replaced: CommandBinding | undefined,
): CommandBinding {
  const when =
    replaced?.when ??
    row.state.command?.defaultBindings?.[0]?.when ??
    CommandFocusContext.GLOBAL
  return {
    id: bindingStorageId(steps),
    surface: CommandSurface.WEB,
    when,
    binding:
      steps.length > 1
        ? { case: 'sequence', value: { steps } }
        : { case: 'combo', value: { combo: steps[0] ?? '' } },
  }
}

// rowBindings returns a row's keys as an override would store them.
export function rowBindings(row: ShortcutRow): CommandBinding[] {
  return row.bindings.map((binding) => storedBinding(binding.source))
}

// withRecordedBinding returns a row's keys with one replaced (slot is its
// index) or one added (slot is null). A key the row already holds is not
// listed twice.
export function withRecordedBinding(
  row: ShortcutRow,
  slot: number | null,
  binding: CommandBinding,
  leaderCombo: string,
  platform: KeybindingPlatform,
): CommandBinding[] {
  const key = bindingKey(binding, leaderCombo, platform)
  const next: CommandBinding[] = []
  const current = rowBindings(row)
  let placed = false
  for (const [index, existing] of current.entries()) {
    if (index === slot) {
      next.push(binding)
      placed = true
      continue
    }
    if (bindingKey(existing, leaderCombo, platform) === key) continue
    next.push(existing)
  }
  if (!placed) next.push(binding)
  return next
}

// ContestedKey is another command that already answers to a recorded key in
// the same place.
export interface ContestedKey {
  commandId: string
  label: string
  // remaining are the other command's keys without the contested one.
  remaining: CommandBinding[]
  // current are all of the other command's keys.
  current: CommandBinding[]
}

// findContestedKeys lists the other commands that answer to a binding's key.
// Shadowed bindings do not count: they already lost the key.
export function findContestedKeys(
  rows: readonly ShortcutRow[],
  commandId: string,
  binding: CommandBinding,
  leaderCombo: string,
  platform: KeybindingPlatform,
): ContestedKey[] {
  const key = bindingKey(binding, leaderCombo, platform)
  const contested: ContestedKey[] = []
  for (const row of rows) {
    if (row.commandId === commandId) continue
    const live = row.bindings.filter((candidate) => !candidate.shadowedBy)
    const holds = live.some(
      (candidate) =>
        bindingKey(candidate.source, leaderCombo, platform) === key,
    )
    if (!holds) continue
    const current = live.map((candidate) => storedBinding(candidate.source))
    contested.push({
      commandId: row.commandId,
      label: row.label,
      current,
      remaining: current.filter(
        (candidate) => bindingKey(candidate, leaderCombo, platform) !== key,
      ),
    })
  }
  return contested
}

// resetAllEdit returns every command the person's keymaps hold to its
// default, in the stores this person can write.
export function resetAllEdit(keymap: Keymap): KeymapEdit {
  const bindings: Record<string, null> = {}
  for (const commandId of [
    ...Object.keys(keymap.account.overrides),
    ...Object.keys(keymap.device.overrides),
  ]) {
    bindings[commandId] = null
  }
  return { kind: 'resetAll', bindings }
}
