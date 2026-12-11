import type { CommandBinding } from '@s4wave/sdk/command/command.pb.js'

import {
  applyKeymapEdit,
  editForDevice,
  editTarget,
  editWritesAccount,
  type ContestedKey,
  type Keymap,
  type KeymapEdit,
  type KeymapStore,
} from './keymap-edit.js'
import type { KeybindingOverrideSet } from './keybinding-overrides.js'

// The state of the keyboard shortcuts tab. It follows ShortcutsEditor.tla:
// mode, deviceOnly and write are the spec's variables of the same names, and
// the edit a write carries is the spec's attempt. Where a command's keys
// live (src, has, contested in the spec) is read from the keymaps, not kept
// here, so the screen cannot disagree with the stores.

// RecordingTarget is what the recorder is recording for.
export type RecordingTarget =
  | {
      kind: 'command'
      commandId: string
      // slot is the index of the binding being changed, or null to add one.
      slot: number | null
      // sequence records several steps, ended with Enter.
      sequence: boolean
    }
  | { kind: 'leader' }

export type EditorMode =
  | { kind: 'list' }
  | {
      kind: 'recording'
      target: RecordingTarget
      // steps are the steps of a key sequence recorded so far.
      steps: string[]
      // held are the modifiers held right now, for the live preview.
      held: string[]
    }
  | {
      kind: 'conflict'
      commandId: string
      slot: number | null
      sequence: boolean
      // binding is the key the person recorded.
      binding: CommandBinding
      // contested are the other commands that answer to it.
      contested: ContestedKey[]
    }

// AccountWrite is the one account write in flight. A pending or failed write
// always carries the edit it applies, so a retry sends the same edit again
// against whatever the account holds by then.
export type AccountWrite =
  | { kind: 'idle' }
  | { kind: 'pending'; edit: KeymapEdit; target: KeymapStore }
  | { kind: 'failed'; edit: KeymapEdit; target: KeymapStore; reason: string }

export type ShortcutFilter = 'all' | 'changed' | 'conflicts' | 'unassigned'

export interface ShortcutsEditorState {
  mode: EditorMode
  // deviceOnly sends the next edit to this device's keymap.
  deviceOnly: boolean
  write: AccountWrite
  query: string
  filter: ShortcutFilter
  // openCommandId is the row expanded for editing.
  openCommandId: string | null
}

export function initialShortcutsEditorState(
  openCommandId: string | null = null,
): ShortcutsEditorState {
  return {
    mode: { kind: 'list' },
    deviceOnly: false,
    write: { kind: 'idle' },
    query: '',
    filter: 'all',
    openCommandId,
  }
}

export type ShortcutsEditorEvent =
  | { type: 'search'; query: string }
  | { type: 'filter'; filter: ShortcutFilter }
  | { type: 'open'; commandId: string | null }
  | { type: 'record'; target: RecordingTarget }
  | { type: 'held'; held: string[] }
  | { type: 'step'; steps: string[] }
  | { type: 'contested'; binding: CommandBinding; contested: ContestedKey[] }
  | { type: 'tryAnother' }
  | { type: 'cancel' }
  | { type: 'deviceOnly'; deviceOnly: boolean }
  // saved: an edit landed on this device at once.
  | { type: 'saved' }
  | { type: 'writeStarted'; edit: KeymapEdit; target: KeymapStore }
  | { type: 'writeLanded' }
  | { type: 'writeFailed'; reason: string }
  | { type: 'retry' }
  // settled: the person discarded a failed write or kept it on this device.
  | { type: 'settled' }

// shortcutsEditorReducer applies one event. An event the current state does
// not offer leaves the state as it is, so a stale click or a late promise
// cannot move the editor somewhere the spec does not reach.
export function shortcutsEditorReducer(
  state: ShortcutsEditorState,
  event: ShortcutsEditorEvent,
): ShortcutsEditorState {
  const idle = state.write.kind === 'idle'
  switch (event.type) {
    case 'search':
      return { ...state, query: event.query }
    case 'filter':
      return { ...state, filter: event.filter }
    case 'open':
      if (state.mode.kind !== 'list') return state
      return { ...state, openCommandId: event.commandId }
    case 'record':
      if (!idle || state.mode.kind !== 'list') return state
      return {
        ...state,
        openCommandId:
          event.target.kind === 'command'
            ? event.target.commandId
            : state.openCommandId,
        mode: { kind: 'recording', target: event.target, steps: [], held: [] },
      }
    case 'held':
      if (state.mode.kind !== 'recording') return state
      return { ...state, mode: { ...state.mode, held: event.held } }
    case 'step':
      if (state.mode.kind !== 'recording') return state
      return { ...state, mode: { ...state.mode, steps: event.steps, held: [] } }
    case 'contested': {
      const mode = state.mode
      if (!idle || mode.kind !== 'recording') return state
      if (mode.target.kind !== 'command') return state
      return {
        ...state,
        mode: {
          kind: 'conflict',
          commandId: mode.target.commandId,
          slot: mode.target.slot,
          sequence: mode.target.sequence,
          binding: event.binding,
          contested: event.contested,
        },
      }
    }
    case 'tryAnother': {
      const mode = state.mode
      if (!idle || mode.kind !== 'conflict') return state
      return {
        ...state,
        mode: {
          kind: 'recording',
          target: {
            kind: 'command',
            commandId: mode.commandId,
            slot: mode.slot,
            sequence: mode.sequence,
          },
          steps: [],
          held: [],
        },
      }
    }
    case 'cancel':
      if (!idle || state.mode.kind === 'list') return state
      return { ...state, mode: { kind: 'list' } }
    case 'deviceOnly':
      if (!idle || state.mode.kind !== 'list') return state
      return { ...state, deviceOnly: event.deviceOnly }
    case 'saved':
      if (!idle) return state
      return { ...state, mode: { kind: 'list' } }
    case 'writeStarted':
      if (!idle) return state
      return {
        ...state,
        mode: { kind: 'list' },
        write: { kind: 'pending', edit: event.edit, target: event.target },
      }
    case 'writeLanded':
      if (state.write.kind !== 'pending') return state
      return { ...state, write: { kind: 'idle' } }
    case 'writeFailed':
      if (state.write.kind !== 'pending') return state
      return {
        ...state,
        write: { ...state.write, kind: 'failed', reason: event.reason },
      }
    case 'retry':
      if (state.write.kind !== 'failed') return state
      return {
        ...state,
        write: {
          kind: 'pending',
          edit: state.write.edit,
          target: state.write.target,
        },
      }
    case 'settled':
      if (state.write.kind !== 'failed') return state
      return { ...state, write: { kind: 'idle' } }
  }
}

// ShortcutAction names a control of the tab, as the spec's Buttons do.
export type ShortcutAction =
  | 'change'
  | 'remove'
  | 'reset'
  | 'resetAll'
  | 'deviceOnly'
  | 'cancel'
  | 'take'
  | 'keepBoth'
  | 'tryAnother'
  | 'retry'
  | 'saveOnDevice'
  | 'discard'

// RowFacts are the facts about one command row that decide its controls.
export interface RowFacts {
  // has is set when the command has any key.
  has: boolean
  // canReset is set when a store this person can write holds its keys.
  canReset: boolean
}

// shownActions is the spec's Shown: the controls on screen for one row. The
// tab draws exactly these, so a control it shows is one the stores accept.
export function shownActions(
  state: ShortcutsEditorState,
  row: RowFacts,
  accountWritable: boolean,
): ReadonlySet<ShortcutAction> {
  if (state.write.kind === 'pending') return new Set()
  if (state.write.kind === 'failed') {
    return new Set<ShortcutAction>(['retry', 'saveOnDevice', 'discard'])
  }
  if (state.mode.kind === 'recording')
    return new Set<ShortcutAction>(['cancel'])
  if (state.mode.kind === 'conflict') {
    return new Set<ShortcutAction>(['take', 'keepBoth', 'tryAnother', 'cancel'])
  }
  const shown = new Set<ShortcutAction>(['change'])
  if (row.has) shown.add('remove')
  if (row.canReset) {
    shown.add('reset')
    shown.add('resetAll')
  }
  if (accountWritable) shown.add('deviceOnly')
  return shown
}

// editorHint is what the tab says to a person with nothing to press.
export function editorHint(state: ShortcutsEditorState): string {
  return state.write.kind === 'pending' ? 'Saving to your account' : ''
}

// KeymapStores is the editor's view of the two keymaps a person owns.
export interface KeymapStores {
  // accountWritable is set when the account keymap accepts writes here.
  accountWritable: boolean
  // read returns both keymaps as they are now.
  read: () => Keymap
  // writeDevice replaces this device's keymap. It cannot fail.
  writeDevice: (next: KeybindingOverrideSet) => void
  // writeAccount replaces the account's keymap if it still is what read
  // returned. It rejects when the account is offline or changed elsewhere.
  writeAccount: (next: KeybindingOverrideSet) => Promise<void>
  // defaults returns a command's built-in keys.
  defaults: (commandId: string) => CommandBinding[]
}

type Dispatch = (event: ShortcutsEditorEvent) => void

function failureReason(error: unknown): string {
  if (error instanceof Error && error.message) return error.message
  return 'Your account did not save the change.'
}

// sendAccountWrite applies a write's edit to the account keymap as it is now
// and, once the account has it, drops the device exceptions the edit
// replaces. The row keeps its old keys until then.
function sendAccountWrite(
  stores: KeymapStores,
  dispatch: Dispatch,
  edit: KeymapEdit,
  target: KeymapStore,
): void {
  const next = applyKeymapEdit(stores.read(), edit, target, true)
  stores.writeAccount(next.account).then(
    () => {
      const before = stores.read()
      const after = applyKeymapEdit(before, edit, target, true)
      if (!sameOverrideSet(before.device, after.device)) {
        stores.writeDevice(after.device)
      }
      dispatch({ type: 'writeLanded' })
    },
    (error: unknown) =>
      dispatch({ type: 'writeFailed', reason: failureReason(error) }),
  )
}

function sameOverrideSet(
  a: KeybindingOverrideSet,
  b: KeybindingOverrideSet,
): boolean {
  return JSON.stringify(a) === JSON.stringify(b)
}

/**
 * saveEdit sends an edit to its store.
 *
 * An edit for this device lands at once. An edit that changes the account
 * starts the one account write; nothing else can be edited until it lands or
 * fails.
 */
export function saveEdit(
  stores: KeymapStores,
  state: ShortcutsEditorState,
  dispatch: Dispatch,
  edit: KeymapEdit,
): void {
  if (state.write.kind !== 'idle') return
  const target = editTarget(stores.accountWritable, state.deviceOnly)
  const keymap = stores.read()
  if (!editWritesAccount(keymap, edit, target, stores.accountWritable)) {
    stores.writeDevice(
      applyKeymapEdit(keymap, edit, target, stores.accountWritable).device,
    )
    dispatch({ type: 'saved' })
    return
  }
  dispatch({ type: 'writeStarted', edit, target })
  sendAccountWrite(stores, dispatch, edit, target)
}

// retryWrite sends a failed write's edit again.
export function retryWrite(
  stores: KeymapStores,
  state: ShortcutsEditorState,
  dispatch: Dispatch,
): void {
  if (state.write.kind !== 'failed') return
  dispatch({ type: 'retry' })
  sendAccountWrite(stores, dispatch, state.write.edit, state.write.target)
}

// saveWriteOnDevice keeps a failed write's edit on this device alone.
export function saveWriteOnDevice(
  stores: KeymapStores,
  state: ShortcutsEditorState,
  dispatch: Dispatch,
): void {
  if (state.write.kind !== 'failed') return
  const keymap = stores.read()
  const edit = editForDevice(keymap, state.write.edit, stores.defaults)
  stores.writeDevice(applyKeymapEdit(keymap, edit, 'device', false).device)
  dispatch({ type: 'settled' })
}
