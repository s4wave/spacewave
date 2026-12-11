import { useCallback, useEffect, useMemo, useReducer, useRef } from 'react'
import {
  CommandSurface,
  type CommandBinding,
} from '@s4wave/sdk/command/command.pb.js'

import { useCommands } from './CommandContext.js'
import { normalizeKeyCombo, type KeybindingPlatform } from './key-combo.js'
import {
  bindingKey,
  buildShortcutRows,
  findContestedKeys,
  recordedBinding,
  resetAllEdit,
  rowBindings,
  storedBinding,
  withRecordedBinding,
  type Keymap,
  type KeymapEdit,
  type ShortcutRow,
} from './keymap-edit.js'
import {
  editorHint,
  initialShortcutsEditorState,
  retryWrite,
  saveEdit,
  saveWriteOnDevice,
  shortcutsEditorReducer,
  shownActions,
  type KeymapStores,
  type RecordingTarget,
  type ShortcutAction,
  type ShortcutFilter,
  type ShortcutsEditorState,
} from './shortcuts-editor-state.js'
import { useAccountKeybindingOverrides } from './useAccountKeybindingOverrides.js'
import { useKeybindingGraph } from './useKeybindingGraph.js'
import { useLocalKeybindingOverrides } from './useLocalKeybindingOverrides.js'
import { useShortcutRecorder } from './useShortcutRecorder.js'

// AccountKeymapAccess says what this person's account keymap allows here.
export type AccountKeymapAccess = 'writable' | 'readOnly' | 'none'

export interface ShortcutsEditorModel {
  state: ShortcutsEditorState
  platform: KeybindingPlatform
  // rows are every command. visibleRows are the ones the search and filter
  // leave.
  rows: ShortcutRow[]
  visibleRows: ShortcutRow[]
  // counts is the number of rows each filter leaves.
  counts: Record<ShortcutFilter, number>
  account: AccountKeymapAccess
  leaderCombo: string
  hintDelayMs: number
  // hint is what the tab says while there is nothing to press.
  hint: string
  // canResetAll is set when a store this person can write holds anything.
  canResetAll: boolean
  shown: (row: ShortcutRow) => ReadonlySet<ShortcutAction>
  // general are the controls that belong to no one row.
  general: ReadonlySet<ShortcutAction>
  search: (query: string) => void
  setFilter: (filter: ShortcutFilter) => void
  open: (commandId: string | null) => void
  record: (target: RecordingTarget) => void
  cancel: () => void
  tryAnother: () => void
  take: () => void
  keepBoth: () => void
  remove: (commandId: string, slot: number) => void
  reset: (commandId: string) => void
  resetAll: () => void
  setDeviceOnly: (deviceOnly: boolean) => void
  setHintDelay: (ms: number) => void
  retry: () => void
  saveOnDevice: () => void
  discard: () => void
}

function rowMatchesQuery(row: ShortcutRow, query: string): boolean {
  const needle = query.trim().toLowerCase()
  if (!needle) return true
  if (row.label.toLowerCase().includes(needle)) return true
  if (row.description.toLowerCase().includes(needle)) return true
  if (row.commandId.toLowerCase().includes(needle)) return true
  return row.bindings.some(
    (binding) =>
      binding.display.toLowerCase().includes(needle) ||
      binding.steps.join(' ').toLowerCase().includes(needle),
  )
}

function rowMatchesFilter(row: ShortcutRow, filter: ShortcutFilter): boolean {
  switch (filter) {
    case 'changed':
      return row.changed
    case 'conflicts':
      return row.conflicts.length > 0
    case 'unassigned':
      return !row.bindings.some((binding) => !binding.shadowedBy)
    default:
      return true
  }
}

// useShortcutsEditor is the keyboard shortcuts tab's model: the rows it
// lists, the reducer that follows ShortcutsEditor.tla, and the edits each
// control sends to the person's keymaps.
export function useShortcutsEditor(
  initialCommandId?: string,
): ShortcutsEditorModel {
  const commands = useCommands()
  const local = useLocalKeybindingOverrides(CommandSurface.WEB)
  const accountKeymap = useAccountKeybindingOverrides(CommandSurface.WEB)
  const graph = useKeybindingGraph(commands, {
    surface: CommandSurface.WEB,
    includeInactive: true,
  })
  const [state, dispatch] = useReducer(
    shortcutsEditorReducer,
    initialCommandId ?? null,
    initialShortcutsEditorState,
  )

  const account: AccountKeymapAccess = !accountKeymap.available
    ? 'none'
    : accountKeymap.readOnly
      ? 'readOnly'
      : 'writable'
  const accountWritable = account === 'writable'
  const platform = graph.platform
  const leaderCombo = graph.leaderCombo

  const keymap = useMemo<Keymap>(
    () => ({
      account: accountKeymap.overrideSet,
      device: local.overrideSet,
    }),
    [accountKeymap.overrideSet, local.overrideSet],
  )
  const rows = useMemo(
    () => buildShortcutRows(commands, graph, keymap, accountWritable),
    [commands, graph, keymap, accountWritable],
  )

  // The stores read through refs so a write that lands later sees the
  // keymaps as they are then, not as they were when it was sent.
  const live = useRef({ keymap, rows, accountKeymap, local, accountWritable })
  useEffect(() => {
    live.current = { keymap, rows, accountKeymap, local, accountWritable }
  })
  const stores = useMemo<KeymapStores>(
    () => ({
      get accountWritable() {
        return live.current.accountWritable
      },
      read: () => live.current.keymap,
      writeDevice: (next) => live.current.local.setOverrideSet(next, []),
      writeAccount: (next) =>
        live.current.accountKeymap.replaceOverrideSet(next),
      defaults: (commandId) =>
        (
          live.current.rows.find((row) => row.commandId === commandId)?.state
            .command?.defaultBindings ?? []
        ).filter(
          (binding: CommandBinding) =>
            binding.surface == null || binding.surface === CommandSurface.WEB,
        ),
    }),
    [],
  )

  const save = useCallback(
    (edit: KeymapEdit) => saveEdit(stores, state, dispatch, edit),
    [stores, state],
  )

  const finishRecording = useCallback(
    (recorded: string[]) => {
      const mode = state.mode
      if (mode.kind !== 'recording') return
      if (mode.target.kind === 'leader') {
        save({
          kind: 'settings',
          bindings: {},
          settings: {
            leaderCombo: recorded[0],
            whichKeyDelayMs: graph.whichKeyDelayMs,
          },
        })
        return
      }
      const { commandId, slot } = mode.target
      const row = rows.find((candidate) => candidate.commandId === commandId)
      if (!row) {
        dispatch({ type: 'cancel' })
        return
      }
      // A step that is the leader key is stored as Leader, so the sequence
      // follows the leader key when the person changes it.
      const leader = normalizeKeyCombo(leaderCombo, platform)
      const steps =
        recorded.length > 1
          ? recorded.map((step) =>
              normalizeKeyCombo(step, platform) === leader ? 'Leader' : step,
            )
          : recorded
      const current = rowBindings(row)
      const binding = recordedBinding(
        row,
        steps,
        slot === null ? undefined : current[slot],
      )
      const next = withRecordedBinding(
        row,
        slot,
        binding,
        leaderCombo,
        platform,
      )
      const keyOf = (candidate: CommandBinding) =>
        bindingKey(candidate, leaderCombo, platform)
      if (current.map(keyOf).join('\n') === next.map(keyOf).join('\n')) {
        dispatch({ type: 'cancel' })
        return
      }
      const contested = findContestedKeys(
        rows,
        commandId,
        binding,
        leaderCombo,
        platform,
      )
      if (contested.length > 0) {
        dispatch({ type: 'contested', binding, contested })
        return
      }
      save({ kind: 'set', bindings: { [commandId]: next } })
    },
    [graph.whichKeyDelayMs, leaderCombo, platform, rows, save, state.mode],
  )

  const recording = state.mode.kind === 'recording' ? state.mode : null
  useShortcutRecorder({
    recording: recording
      ? {
          sequence:
            recording.target.kind === 'command' && recording.target.sequence,
          steps: recording.steps,
        }
      : null,
    onHeld: (held) => dispatch({ type: 'held', held }),
    onStep: (steps) => dispatch({ type: 'step', steps }),
    onDone: finishRecording,
    onCancel: () => dispatch({ type: 'cancel' }),
  })

  const settleConflict = useCallback(
    (kind: 'take' | 'both') => {
      const mode = state.mode
      if (mode.kind !== 'conflict') return
      const row = rows.find(
        (candidate) => candidate.commandId === mode.commandId,
      )
      if (!row) {
        dispatch({ type: 'cancel' })
        return
      }
      const bindings: Record<string, CommandBinding[]> = {
        [mode.commandId]: withRecordedBinding(
          row,
          mode.slot,
          mode.binding,
          leaderCombo,
          platform,
        ),
      }
      for (const other of mode.contested) {
        bindings[other.commandId] =
          kind === 'take' ? other.remaining : other.current
      }
      save({ kind, bindings })
    },
    [leaderCombo, platform, rows, save, state.mode],
  )

  const remove = useCallback(
    (commandId: string, slot: number) => {
      const row = rows.find((candidate) => candidate.commandId === commandId)
      if (!row) return
      save({
        kind: 'remove',
        bindings: {
          [commandId]: row.bindings
            .filter((_, index) => index !== slot)
            .map((binding) => storedBinding(binding.source)),
        },
      })
    },
    [rows, save],
  )

  const visibleRows = useMemo(
    () =>
      rows.filter(
        (row) =>
          rowMatchesQuery(row, state.query) &&
          rowMatchesFilter(row, state.filter),
      ),
    [rows, state.query, state.filter],
  )
  const counts = useMemo(() => {
    const matching = rows.filter((row) => rowMatchesQuery(row, state.query))
    const count = (filter: ShortcutFilter) =>
      matching.filter((row) => rowMatchesFilter(row, filter)).length
    return {
      all: count('all'),
      changed: count('changed'),
      conflicts: count('conflicts'),
      unassigned: count('unassigned'),
    }
  }, [rows, state.query])

  const canResetAll =
    Object.keys(keymap.device.overrides).length > 0 ||
    Object.keys(keymap.device.settings).length > 0 ||
    (accountWritable &&
      (Object.keys(keymap.account.overrides).length > 0 ||
        Object.keys(keymap.account.settings).length > 0))

  return {
    state,
    platform,
    rows,
    visibleRows,
    counts,
    account,
    leaderCombo,
    hintDelayMs: graph.whichKeyDelayMs,
    hint: editorHint(state),
    canResetAll,
    shown: (row) =>
      shownActions(
        state,
        { has: row.bindings.length > 0, canReset: row.canReset },
        accountWritable,
      ),
    general: shownActions(
      state,
      { has: true, canReset: canResetAll },
      accountWritable,
    ),
    search: (query) => dispatch({ type: 'search', query }),
    setFilter: (filter) => dispatch({ type: 'filter', filter }),
    open: (commandId) => dispatch({ type: 'open', commandId }),
    record: (target) => dispatch({ type: 'record', target }),
    cancel: () => dispatch({ type: 'cancel' }),
    tryAnother: () => dispatch({ type: 'tryAnother' }),
    take: () => settleConflict('take'),
    keepBoth: () => settleConflict('both'),
    remove,
    reset: (commandId) =>
      save({ kind: 'reset', bindings: { [commandId]: null } }),
    resetAll: () => save(resetAllEdit(keymap)),
    setDeviceOnly: (deviceOnly) => dispatch({ type: 'deviceOnly', deviceOnly }),
    setHintDelay: (ms) =>
      save({
        kind: 'settings',
        bindings: {},
        settings: { leaderCombo, whichKeyDelayMs: ms },
      }),
    retry: () => retryWrite(stores, state, dispatch),
    saveOnDevice: () => saveWriteOnDevice(stores, state, dispatch),
    discard: () => dispatch({ type: 'settled' }),
  }
}
