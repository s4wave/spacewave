import type React from 'react'
import {
  CommandFocusContext,
  CommandSurface,
  type CommandBinding,
} from '@s4wave/sdk/command/command.pb.js'
import type { CommandState } from '@s4wave/sdk/command/registry/registry.pb.js'

export type ListCommandScope = 'list' | 'tree'

export type ListCommandAction =
  | 'select-all'
  | 'open'
  | 'move-up'
  | 'move-down'
  | 'first'
  | 'last'
  | 'toggle-select'
  | 'toggle-node'
  | 'collapse-or-parent'
  | 'expand-or-child'

export interface ListKeySpec {
  // key is the KeyboardEvent.key value matched for this binding.
  key: string
  // mod requires Ctrl or Meta when true, and forbids both when false.
  // Omit to allow with or without Ctrl/Meta (e.g. focus-only movement).
  mod?: boolean
  // shift requires Shift when true; omit to allow with or without Shift.
  shift?: boolean
  // combo is the display binding string in the command graph.
  combo: string
}

export interface ListCommandBindingEntry {
  action: ListCommandAction
  commandId: string
  label: string
  scopes: readonly ListCommandScope[]
  keys: readonly ListKeySpec[]
}

// LIST_COMMAND_BINDINGS is the single source of truth for list and tree
// keyboard navigation, used by List.tsx, Tree.tsx, and ShortcutsCheatSheet.tsx.
export const LIST_COMMAND_BINDINGS: readonly ListCommandBindingEntry[] = [
  {
    action: 'move-up',
    commandId: 'list.move-up',
    label: 'Move up',
    scopes: ['list', 'tree'],
    keys: [
      { key: 'ArrowUp', combo: 'ArrowUp' },
      { key: 'k', combo: 'K' },
      { key: 'K', shift: true, combo: 'Shift+K' },
    ],
  },
  {
    action: 'move-down',
    commandId: 'list.move-down',
    label: 'Move down',
    scopes: ['list', 'tree'],
    keys: [
      { key: 'ArrowDown', combo: 'ArrowDown' },
      { key: 'j', combo: 'J' },
      { key: 'J', shift: true, combo: 'Shift+J' },
    ],
  },
  {
    action: 'first',
    commandId: 'list.first',
    label: 'First item',
    scopes: ['list', 'tree'],
    keys: [{ key: 'Home', combo: 'Home' }],
  },
  {
    action: 'last',
    commandId: 'list.last',
    label: 'Last item',
    scopes: ['list', 'tree'],
    keys: [{ key: 'End', combo: 'End' }],
  },
  {
    action: 'open',
    commandId: 'list.open',
    label: 'Open selected',
    scopes: ['list'],
    keys: [
      { key: 'Enter', mod: false, combo: 'Enter' },
      { key: ' ', mod: false, combo: 'Space' },
      { key: 'o', mod: true, combo: 'CmdOrCtrl+O' },
    ],
  },
  {
    action: 'open',
    commandId: 'tree.open',
    label: 'Open item',
    scopes: ['tree'],
    keys: [
      { key: 'Enter', mod: false, combo: 'Enter' },
      { key: 'Enter', mod: true, combo: 'CmdOrCtrl+Enter' },
      { key: 'o', mod: true, combo: 'CmdOrCtrl+O' },
    ],
  },
  {
    action: 'toggle-node',
    commandId: 'tree.toggle-node',
    label: 'Expand or select',
    scopes: ['tree'],
    keys: [{ key: ' ', combo: 'Space' }],
  },
  {
    action: 'toggle-select',
    commandId: 'list.toggle-select',
    label: 'Toggle selection',
    scopes: ['list'],
    keys: [
      { key: ' ', mod: true, combo: 'CmdOrCtrl+Space' },
      { key: 'Enter', mod: true, combo: 'CmdOrCtrl+Enter' },
    ],
  },
  {
    action: 'select-all',
    commandId: 'list.select-all',
    label: 'Select all',
    scopes: ['list'],
    keys: [{ key: 'a', mod: true, combo: 'CmdOrCtrl+A' }],
  },
  {
    action: 'collapse-or-parent',
    commandId: 'list.collapse-or-parent',
    label: 'Collapse or parent',
    scopes: ['tree'],
    keys: [
      { key: 'ArrowLeft', combo: 'ArrowLeft' },
      { key: 'h', combo: 'H' },
    ],
  },
  {
    action: 'expand-or-child',
    commandId: 'list.expand-or-child',
    label: 'Expand or first child',
    scopes: ['tree'],
    keys: [
      { key: 'ArrowRight', combo: 'ArrowRight' },
      { key: 'l', combo: 'L' },
    ],
  },
]

export interface MatchedListCommand {
  action: ListCommandAction
  spec: ListKeySpec
}

// matchListCommandAction matches a keyboard event against LIST_COMMAND_BINDINGS
// for the given scope (list or tree).
export function matchListCommandAction(
  event: Pick<
    React.KeyboardEvent,
    'key' | 'ctrlKey' | 'metaKey' | 'shiftKey' | 'altKey'
  >,
  scope: ListCommandScope,
): MatchedListCommand | undefined {
  if (event.altKey) return undefined
  const hasMod = event.ctrlKey || event.metaKey
  for (const entry of LIST_COMMAND_BINDINGS) {
    if (!entry.scopes.includes(scope)) continue
    for (const spec of entry.keys) {
      if (event.key !== spec.key) continue
      if (spec.mod !== undefined && hasMod !== spec.mod) continue
      if (spec.shift !== undefined && event.shiftKey !== spec.shift) continue
      return { action: entry.action, spec }
    }
  }
  return undefined
}

// scopeContexts maps each scope to the focus context its surface activates.
const scopeContexts: Record<ListCommandScope, CommandFocusContext> = {
  list: CommandFocusContext.LIST,
  tree: CommandFocusContext.TREE,
}

const cachedListCommandStates: CommandState[] = LIST_COMMAND_BINDINGS.map(
  (entry): CommandState => {
    const shown = entry.keys.filter((spec) => !spec.shift)
    const defaultBindings: CommandBinding[] = entry.scopes.flatMap((scope) =>
      shown.map((spec, index) => ({
        id: entry.commandId + '.' + scope + '.' + String(index),
        surface: CommandSurface.WEB,
        when: scopeContexts[scope],
        binding: { case: 'combo', value: { combo: spec.combo } },
      })),
    )
    return {
      active: true,
      enabled: true,
      command: {
        commandId: entry.commandId,
        label: entry.label,
        defaultBindings,
      },
    } as CommandState
  },
)

// listCommandStates returns CommandState entries for LIST_COMMAND_BINDINGS, each
// bound in the focus contexts of its scopes, so ShortcutsCheatSheet renders the
// same table.
export function listCommandStates(): readonly CommandState[] {
  return cachedListCommandStates
}
