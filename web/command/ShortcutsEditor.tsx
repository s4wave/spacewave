import { useEffect, useId, useRef, useState, type ReactNode } from 'react'
import { isDesktop } from '@aptre/bldr'
import { LuChevronDown, LuChevronRight } from 'react-icons/lu'

import { Button } from '@s4wave/web/ui/button.js'
import { Input } from '@s4wave/web/ui/input.js'
import { SegmentedControl } from '@s4wave/web/ui/SegmentedControl.js'
import { cn } from '@s4wave/web/style/utils.js'

import { isBrowserReservedCombo } from './key-combo.js'
import {
  bindingSteps,
  shortcutGroups,
  type ShortcutRow,
} from './keymap-edit.js'
import {
  focusContextPlace,
  type ResolvedCommandBinding,
} from './KeybindingResolver.js'
import { Shortcut } from './Shortcut.js'
import type {
  EditorMode,
  ShortcutAction,
  ShortcutFilter,
} from './shortcuts-editor-state.js'
import {
  useShortcutsEditor,
  type ShortcutsEditorModel,
} from './useShortcutsEditor.js'

export interface ShortcutsEditorProps {
  // initialCommandId opens that command's row for editing.
  initialCommandId?: string
}

const filterLabels: Record<ShortcutFilter, string> = {
  all: 'All',
  changed: 'Changed',
  conflicts: 'Conflicts',
  unassigned: 'Unassigned',
}

const emptyFilterText: Record<ShortcutFilter, string> = {
  all: 'No commands are registered yet.',
  changed: 'You have not changed any shortcuts.',
  conflicts: 'No two commands share a shortcut.',
  unassigned: 'Every command has a shortcut.',
}

const hintDelays = [
  { ms: 0, label: 'Right away' },
  { ms: 300, label: 'After 0.3 seconds' },
  { ms: 1000, label: 'After 1 second' },
]

// rowGrid is the one column template every row and the column header share:
// command, where the shortcut works, and the shortcut. The middle column
// only exists when the pane is wide enough for it.
const rowGrid = 'shortcut-row-grid'

/**
 * ShortcutsEditor is the keyboard shortcuts tab: every command with the keys
 * that run it, searchable, and editable in place.
 *
 * It draws the controls shownActions returns for each row and nothing else,
 * so a control on screen is one the keymaps accept. See ShortcutsEditor.tla.
 */
export function ShortcutsEditor({ initialCommandId }: ShortcutsEditorProps) {
  const model = useShortcutsEditor(initialCommandId)
  const { state } = model
  const searchId = useId()
  const [confirmingReset, setConfirmingReset] = useState(false)
  const general = model.general

  // Return focus to the row being edited once a recording or a question
  // about it ends, so the keyboard stays where the person was working.
  const rootRef = useRef<HTMLDivElement>(null)
  const modeKind = state.mode.kind
  const openCommandId = state.openCommandId
  useEffect(() => {
    if (modeKind !== 'list' || !openCommandId) return
    const root = rootRef.current
    if (!root || root.contains(document.activeElement)) return
    root
      .querySelector<HTMLElement>(
        `[data-shortcut-row="${CSS.escape(openCommandId)}"]`,
      )
      ?.focus()
  }, [modeKind, openCommandId])

  const groups = shortcutGroups
    .map((group) => ({
      group,
      rows: model.visibleRows.filter((row) => row.group === group),
    }))
    .filter((entry) => entry.rows.length > 0)

  return (
    <div
      ref={rootRef}
      className="bg-background text-foreground @container flex h-full min-h-0 w-full flex-col"
    >
      <header className="border-foreground/10 flex flex-wrap items-center gap-x-4 gap-y-3 border-b px-4 py-3">
        <h1 className="text-lg font-semibold tracking-tight">
          Keyboard shortcuts
        </h1>
        <label htmlFor={searchId} className="sr-only">
          Search commands and shortcuts
        </label>
        <Input
          id={searchId}
          type="search"
          value={state.query}
          onChange={(event) => model.search(event.target.value)}
          placeholder="Search commands or keys"
          className="h-8 min-w-40 flex-1 @2xl:max-w-xs"
        />
        <SegmentedControl
          label="Show"
          className="w-full @2xl:w-auto"
          value={state.filter}
          onChange={model.setFilter}
          options={(Object.keys(filterLabels) as ShortcutFilter[]).map(
            (filter) => ({
              value: filter,
              label:
                filter === 'all'
                  ? filterLabels[filter]
                  : `${filterLabels[filter]} ${model.counts[filter]}`,
            }),
          )}
        />
      </header>

      {/* A pending or failed write takes this bar's place: its status says
          where the change is, and nothing here can be pressed until then. */}
      {state.write.kind === 'idle' && (
        <div className="border-foreground/10 flex min-h-12 flex-wrap items-center gap-x-4 gap-y-2 border-b px-4 py-1.5">
          <SaveTarget model={model} shown={general} />
          <div className="ml-auto flex items-center gap-2">
            {confirmingReset && general.has('resetAll') ? (
              <>
                <span className="text-foreground-alt text-xs">
                  Return every shortcut to its default?
                </span>
                <Button
                  variant="destructiveOutline"
                  size="xs"
                  onClick={() => {
                    setConfirmingReset(false)
                    model.resetAll()
                  }}
                >
                  Reset all
                </Button>
                <Button
                  variant="ghost"
                  size="xs"
                  onClick={() => setConfirmingReset(false)}
                >
                  Keep them
                </Button>
              </>
            ) : (
              general.has('resetAll') && (
                <Button
                  variant="ghost"
                  size="xs"
                  onClick={() => setConfirmingReset(true)}
                >
                  Reset all
                </Button>
              )
            )}
          </div>
        </div>
      )}

      <WriteStatus model={model} />

      <div className="min-h-0 flex-1 overflow-y-auto">
        <div
          aria-hidden="true"
          className={cn(
            rowGrid,
            'text-foreground-alt border-foreground/10 bg-background sticky top-0 z-10 border-b py-1.5 pr-4 pl-10 text-xs',
          )}
        >
          <span>Command</span>
          <span className="hidden @2xl:block">Where</span>
          <span>Shortcut</span>
        </div>
        {groups.map(({ group, rows }) => (
          <ShortcutGroup key={group} group={group} rows={rows} model={model} />
        ))}
        {groups.length === 0 && (
          <div className="text-foreground-alt flex flex-col items-start gap-2 px-4 py-8 text-sm">
            {state.query.trim() ? (
              <>
                <p>
                  No {state.filter === 'all' ? '' : 'matching '}commands for “
                  {state.query.trim()}”.
                </p>
                <Button
                  variant="outline"
                  size="xs"
                  onClick={() => model.search('')}
                >
                  Clear search
                </Button>
              </>
            ) : (
              <p>{emptyFilterText[state.filter]}</p>
            )}
          </div>
        )}
        <KeySequenceSettings model={model} />
      </div>
    </div>
  )
}

// SaveTarget says where the next change is saved and, when the account takes
// writes, lets the person keep it on this device instead.
function SaveTarget({
  model,
  shown,
}: {
  model: ShortcutsEditorModel
  shown: ReadonlySet<ShortcutAction>
}) {
  if (model.account === 'writable') {
    if (!shown.has('deviceOnly')) {
      return (
        <p className="text-foreground-alt text-xs">
          {model.state.deviceOnly
            ? 'Changes are saved on this device.'
            : 'Changes are saved to your account.'}
        </p>
      )
    }
    return (
      <div className="flex items-center gap-2">
        <span className="text-foreground-alt text-xs">Save changes to</span>
        <SegmentedControl
          label="Save changes to"
          className="w-56"
          value={model.state.deviceOnly ? 'device' : 'account'}
          onChange={(value) => model.setDeviceOnly(value === 'device')}
          options={[
            { value: 'account', label: 'My account' },
            { value: 'device', label: 'Only this device' },
          ]}
        />
      </div>
    )
  }
  return (
    <p className="text-foreground-alt text-xs">
      {model.account === 'readOnly'
        ? 'Your account’s shortcuts cannot be changed from this session. Changes are saved on this device.'
        : 'Changes are saved on this device.'}
    </p>
  )
}

// WriteStatus is the one account write: what is being saved, or why it did
// not save and the three ways out.
function WriteStatus({ model }: { model: ShortcutsEditorModel }) {
  const write = model.state.write
  if (write.kind === 'idle') return null
  if (write.kind === 'pending') {
    return (
      <p
        role="status"
        className="border-foreground/10 text-foreground-alt flex min-h-12 items-center border-b px-4 py-1.5 text-xs"
      >
        {model.hint}…
      </p>
    )
  }
  return (
    <div
      role="alert"
      className="border-destructive/30 bg-destructive/5 flex min-h-12 flex-wrap items-center gap-x-3 gap-y-2 border-b px-4 py-1.5"
    >
      <p className="text-foreground min-w-0 flex-1 text-xs">
        Your account did not save the change. {write.reason}
      </p>
      <div className="flex gap-2">
        <Button variant="outline" size="xs" onClick={model.retry}>
          Try again
        </Button>
        <Button variant="outline" size="xs" onClick={model.saveOnDevice}>
          Save on this device
        </Button>
        <Button variant="ghost" size="xs" onClick={model.discard}>
          Discard
        </Button>
      </div>
    </div>
  )
}

function ShortcutGroup({
  group,
  rows,
  model,
}: {
  group: string
  rows: ShortcutRow[]
  model: ShortcutsEditorModel
}) {
  const headingId = useId()
  return (
    <section aria-labelledby={headingId} className="pt-4">
      <h2
        id={headingId}
        className="text-foreground-alt px-4 pb-1 text-xs font-semibold"
      >
        {group}
      </h2>
      <ul className="divide-foreground/6 border-foreground/6 divide-y border-y">
        {rows.map((row) => (
          <ShortcutRowItem key={row.commandId} row={row} model={model} />
        ))}
      </ul>
    </section>
  )
}

// rowNote is the row's second line: what changed about its keys, else what
// the command does.
function rowNote(row: ShortcutRow): string {
  const conflict = row.conflicts[0]
  if (conflict) {
    const other = conflict.bindings.find(
      (binding) => binding.commandId !== row.commandId,
    )
    return other
      ? `Shares a shortcut with ${other.label}`
      : 'Shares a shortcut with another command'
  }
  if (row.source === 'device') return 'Changed on this device'
  if (row.source === 'account') return 'Changed'
  return row.description
}

function ShortcutRowItem({
  row,
  model,
}: {
  row: ShortcutRow
  model: ShortcutsEditorModel
}) {
  const { state } = model
  const open = state.openCommandId === row.commandId
  const panelId = useId()
  const live = row.bindings.filter((binding) => !binding.shadowedBy)
  const note = rowNote(row)
  const place = row.bindings[0]?.context
  return (
    <li>
      <button
        type="button"
        data-shortcut-row={row.commandId}
        aria-expanded={open}
        aria-controls={open ? panelId : undefined}
        onClick={() => model.open(open ? null : row.commandId)}
        className={cn(
          'hover:bg-foreground/5 focus-visible:ring-ring/50 flex min-h-11 w-full items-center gap-2 py-1.5 pr-4 pl-4 text-left outline-none focus-visible:ring-2 focus-visible:ring-inset',
          open && 'bg-foreground/5',
        )}
      >
        <span className="text-foreground-alt flex w-4 shrink-0" aria-hidden>
          {open ? <LuChevronDown /> : <LuChevronRight />}
        </span>
        <span className={cn(rowGrid, 'min-w-0 flex-1')}>
          <span className="min-w-0">
            <span className="block truncate text-sm">{row.label}</span>
            {note && (
              <span
                className={cn(
                  'block truncate text-xs',
                  row.conflicts.length > 0
                    ? 'text-warning'
                    : 'text-foreground-alt',
                )}
              >
                {note}
              </span>
            )}
          </span>
          <span className="text-foreground-alt hidden truncate text-xs @2xl:block">
            {place === undefined ? '' : focusContextPlace(place)}
          </span>
          <span className="flex min-w-0 flex-wrap items-center justify-start gap-1.5">
            {live.length > 0 ? (
              live.map((binding) => (
                <Shortcut
                  key={binding.bindingId}
                  steps={binding.steps}
                  platform={model.platform}
                />
              ))
            ) : (
              <span className="text-foreground-alt/60 text-xs">None</span>
            )}
          </span>
        </span>
      </button>
      {open && <RowEditor id={panelId} row={row} model={model} />}
    </li>
  )
}

function recordingSlot(mode: EditorMode, commandId: string): number | null {
  if (mode.kind === 'list') return null
  if (mode.kind === 'recording') {
    return mode.target.kind === 'command' && mode.target.commandId === commandId
      ? (mode.target.slot ?? -1)
      : null
  }
  return mode.commandId === commandId ? (mode.slot ?? -1) : null
}

// RowEditor is the open row: each of the command's shortcuts with its
// controls, and the recorder or the taken-key question in the line being
// edited.
function RowEditor({
  id,
  row,
  model,
}: {
  id: string
  row: ShortcutRow
  model: ShortcutsEditorModel
}) {
  const { state } = model
  const shown = model.shown(row)
  // editing is the binding line the recorder or question replaces: an index,
  // -1 for a new line, or null when this row is not being edited.
  const editing = recordingSlot(state.mode, row.commandId)
  const idle = state.mode.kind === 'list'
  // Keep the whole panel on screen when it opens and when the recorder or a
  // question changes its height, so its controls are never below the fold.
  const panelRef = useRef<HTMLDivElement>(null)
  const modeKind = state.mode.kind
  useEffect(() => {
    panelRef.current?.scrollIntoView({ block: 'nearest' })
  }, [modeKind])
  return (
    <div
      id={id}
      ref={panelRef}
      className="bg-foreground/5 border-foreground/6 flex flex-col gap-2 border-t py-3 pr-4 pl-10"
    >
      {row.description && (
        <p className="text-foreground-alt text-xs">{row.description}</p>
      )}
      {row.bindings.length === 0 && editing === null && (
        <p className="text-foreground-alt text-xs">
          No shortcut runs this command.
        </p>
      )}
      <ul className="flex flex-col gap-1.5">
        {row.bindings.map((binding, index) =>
          editing === index ? (
            <li key={binding.bindingId}>
              <EditStrip model={model} />
            </li>
          ) : (
            <BindingLine
              key={binding.bindingId}
              binding={binding}
              model={model}
              actions={
                idle && (
                  <>
                    {shown.has('change') && (
                      <Button
                        variant="outline"
                        size="xs"
                        aria-label={`Change ${binding.display}`}
                        onClick={() =>
                          model.record({
                            kind: 'command',
                            commandId: row.commandId,
                            slot: index,
                            sequence: binding.kind === 'sequence',
                          })
                        }
                      >
                        Change
                      </Button>
                    )}
                    {shown.has('remove') && (
                      <Button
                        variant="ghost"
                        size="xs"
                        aria-label={`Remove ${binding.display}`}
                        onClick={() => model.remove(row.commandId, index)}
                      >
                        Remove
                      </Button>
                    )}
                  </>
                )
              }
            />
          ),
        )}
        {editing === -1 && (
          <li>
            <EditStrip model={model} />
          </li>
        )}
      </ul>
      {idle && (shown.has('change') || shown.has('reset')) && (
        <div className="flex flex-wrap items-center gap-2 pt-1">
          {shown.has('change') && (
            <>
              <Button
                variant="outline"
                size="xs"
                onClick={() =>
                  model.record({
                    kind: 'command',
                    commandId: row.commandId,
                    slot: null,
                    sequence: false,
                  })
                }
              >
                Add shortcut
              </Button>
              <Button
                variant="outline"
                size="xs"
                onClick={() =>
                  model.record({
                    kind: 'command',
                    commandId: row.commandId,
                    slot: null,
                    sequence: true,
                  })
                }
              >
                Add key sequence
              </Button>
            </>
          )}
          {shown.has('reset') && (
            <Button
              variant="ghost"
              size="xs"
              className="ml-auto"
              onClick={() => model.reset(row.commandId)}
            >
              Reset to default
            </Button>
          )}
        </div>
      )}
    </div>
  )
}

function BindingLine({
  binding,
  model,
  actions,
}: {
  binding: ResolvedCommandBinding
  model: ShortcutsEditorModel
  actions: ReactNode
}) {
  const reserved =
    !isDesktop &&
    binding.kind === 'combo' &&
    isBrowserReservedCombo(binding.steps[0] ?? '', model.platform)
  const taker = binding.shadowedBy
    ? model.rows.find((row) => row.commandId === binding.shadowedBy)?.label
    : undefined
  return (
    <li className="flex min-h-7 flex-wrap items-center gap-x-3 gap-y-1">
      <Shortcut
        steps={binding.steps}
        platform={model.platform}
        muted={Boolean(binding.shadowedBy)}
      />
      <span className="text-foreground-alt min-w-0 flex-1 text-xs">
        {binding.shadowedBy
          ? `Does not run here: ${taker ?? 'another command'} has this key.`
          : reserved
            ? 'The browser keeps this key. It works in the desktop app.'
            : focusContextPlace(binding.context)}
      </span>
      <span className="flex shrink-0 gap-2">{actions}</span>
    </li>
  )
}

// EditStrip is the recorder while the person presses keys, and the question
// about a key another command already has.
function EditStrip({ model }: { model: ShortcutsEditorModel }) {
  const mode = model.state.mode
  if (mode.kind === 'list') return null
  if (mode.kind === 'recording') {
    const sequence = mode.target.kind === 'command' && mode.target.sequence
    return (
      <div
        role="group"
        aria-label="Recording a shortcut"
        className="border-brand/50 bg-background flex min-h-9 flex-wrap items-center gap-x-3 gap-y-1 rounded border px-2 py-1"
      >
        {(mode.steps.length > 0 || mode.held.length > 0) && (
          <Shortcut
            steps={[
              ...mode.steps,
              ...(mode.held.length > 0 ? [`${mode.held.join('+')}+…`] : []),
            ]}
            platform={model.platform}
          />
        )}
        <p role="status" className="text-foreground min-w-0 flex-1 text-xs">
          {sequence
            ? mode.steps.length > 1
              ? 'Press the next key, or Enter to finish.'
              : 'Press each key in turn.'
            : 'Press the new shortcut.'}{' '}
          <span className="text-foreground-alt">Esc cancels.</span>
        </p>
        <Button variant="ghost" size="xs" onClick={model.cancel}>
          Cancel
        </Button>
      </div>
    )
  }
  const others = mode.contested.map((other) => other.label)
  const names =
    others.length > 1
      ? `${others.slice(0, -1).join(', ')} and ${others[others.length - 1]}`
      : others[0]
  const steps = bindingSteps(mode.binding).map((step) =>
    step === 'Leader' ? model.leaderCombo : step,
  )
  return (
    <div
      role="group"
      aria-label="That key is already used"
      className="border-warning/50 bg-background flex flex-col gap-2 rounded border px-2 py-2"
    >
      <p
        role="status"
        className="text-foreground flex flex-wrap items-center gap-x-2 gap-y-1 text-xs"
      >
        <Shortcut steps={steps} platform={model.platform} />
        <span>
          already runs {names}. Keeping both asks which one to run each time you
          press it.
        </span>
      </p>
      <div className="flex flex-wrap gap-2">
        <Button variant="outline" size="xs" onClick={model.take}>
          Take it
        </Button>
        <Button variant="outline" size="xs" onClick={model.keepBoth}>
          Keep both
        </Button>
        <Button variant="outline" size="xs" onClick={model.tryAnother}>
          Try another
        </Button>
        <Button variant="ghost" size="xs" onClick={model.cancel}>
          Cancel
        </Button>
      </div>
    </div>
  )
}

// KeySequenceSettings holds the two settings of key sequences: the leader
// key that starts one, and when the list of next keys appears.
function KeySequenceSettings({ model }: { model: ShortcutsEditorModel }) {
  const headingId = useId()
  const delayId = useId()
  const mode = model.state.mode
  const idle = mode.kind === 'list' && model.state.write.kind === 'idle'
  const recordingLeader =
    mode.kind === 'recording' && mode.target.kind === 'leader'
  const delays = hintDelays.some((delay) => delay.ms === model.hintDelayMs)
    ? hintDelays
    : [
        ...hintDelays,
        { ms: model.hintDelayMs, label: `After ${model.hintDelayMs} ms` },
      ]
  return (
    <section aria-labelledby={headingId} className="pt-6 pb-10">
      <h2
        id={headingId}
        className="text-foreground-alt px-4 pb-1 text-xs font-semibold"
      >
        Key sequences
      </h2>
      <div className="divide-foreground/6 border-foreground/6 divide-y border-y">
        <div className="flex min-h-11 flex-wrap items-center gap-x-3 gap-y-2 py-1.5 pr-4 pl-10">
          <div className="min-w-0 flex-1">
            <p className="text-sm">Leader key</p>
            <p className="text-foreground-alt text-xs">
              Starts a key sequence. The next keys are listed as you go.
            </p>
          </div>
          {recordingLeader ? (
            <div className="w-full @2xl:w-80">
              <EditStrip model={model} />
            </div>
          ) : (
            <>
              <Shortcut steps={[model.leaderCombo]} platform={model.platform} />
              {idle && (
                <Button
                  variant="outline"
                  size="xs"
                  aria-label="Change the leader key"
                  onClick={() => model.record({ kind: 'leader' })}
                >
                  Change
                </Button>
              )}
            </>
          )}
        </div>
        <div className="flex min-h-11 flex-wrap items-center gap-x-3 gap-y-2 py-1.5 pr-4 pl-10">
          <label htmlFor={delayId} className="min-w-0 flex-1 py-0.5 text-sm">
            List the next keys
          </label>
          <select
            id={delayId}
            value={model.hintDelayMs}
            disabled={!idle}
            onChange={(event) => model.setHintDelay(Number(event.target.value))}
            className="border-foreground/10 bg-background text-foreground focus-visible:ring-ring/50 h-7 rounded border px-2 text-xs outline-none focus-visible:ring-2 disabled:opacity-60"
          >
            {delays.map((delay) => (
              <option key={delay.ms} value={delay.ms}>
                {delay.label}
              </option>
            ))}
          </select>
        </div>
      </div>
    </section>
  )
}
