import { useId, useState, type FormEvent } from 'react'
import {
  LuCpu,
  LuHardDrive,
  LuLoaderCircle,
  LuRadioTower,
  LuTerminal,
  LuX,
} from 'react-icons/lu'

import { Badge, type BadgeVariant } from '@s4wave/web/ui/badge.js'
import { Button } from '@s4wave/web/ui/button.js'
import { Input } from '@s4wave/web/ui/input.js'
import { cn } from '@s4wave/web/style/utils.js'

import {
  EMBEDDED_TARGET,
  availableTargetActions,
  isExternalTarget,
  parseTargetDisplay,
  readPlaneLabel,
  selectTargetEvent,
  type ExternalTarget,
  type MountedTarget,
  type MultiTargetUserEvent,
  type MultiTargetWorkspaceState,
  type RuntimeTarget,
  type RuntimeTargetKind,
  type RuntimeTargetPhase,
  type RuntimeTargetState,
  type RuntimeTargetUserEvent,
  type TargetAction,
  type TargetDisplay,
} from './runtime-target-state.js'

// RuntimeTargetSwitcherProps configures a RuntimeTargetSwitcher.
export interface RuntimeTargetSwitcherProps {
  // state is the switcher state, owned by the component that runs the dialer.
  state: RuntimeTargetState
  // onEvent receives each press as a reducer event.
  onEvent: (event: RuntimeTargetUserEvent) => void
  // className is appended to the root's class list.
  className?: string
}

// phaseBadge is the status badge for each phase.
const phaseBadge: Record<
  RuntimeTargetPhase,
  { label: string; variant: BadgeVariant }
> = {
  disconnected: { label: 'Disconnected', variant: 'muted' },
  connecting: { label: 'Connecting', variant: 'outline' },
  attached: { label: 'Connected', variant: 'success' },
  reconnecting: { label: 'Reconnecting', variant: 'outline' },
  error: { label: 'Failed', variant: 'conflict' },
}

// endLabel names the press that sends Disconnect for what it ends.
const endLabel: Partial<Record<TargetAction, string>> = {
  cancel: 'Cancel',
  disconnect: 'Disconnect',
  dismiss: 'Dismiss',
}

// kindIcon is the icon for each kind of runtime.
const kindIcon: Record<RuntimeTargetKind, typeof LuCpu> = {
  embedded: LuCpu,
  local_daemon: LuHardDrive,
  remote_ssh: LuTerminal,
  remote_quic: LuRadioTower,
}

// displayOf labels target, falling back to its raw URI for a saved target
// the parser no longer accepts.
function displayOf(target: RuntimeTarget): TargetDisplay {
  return (
    parseTargetDisplay(target.uri) ?? { target, label: target.uri, detail: '' }
  )
}

// headerTarget is the target the header names in state: the attached one,
// the one being dialed, or the one that failed.
function headerTarget(state: RuntimeTargetState): RuntimeTarget | null {
  return (
    state.activeTarget ?? state.pendingTarget ?? state.lastError?.target ?? null
  )
}

// RuntimeTargetSwitcher shows which Spacewave runtime this shell is attached
// to and switches it: the embedded core, a saved daemon, or a daemon at a
// typed unix://, ssh:// or quic:// address. It renders state and sends
// presses to onEvent. It is an inline-size container, so it fits a popover,
// a bar or a settings pane: under 18rem it drops the address lines.
export function RuntimeTargetSwitcher({
  state,
  onEvent,
  className,
}: RuntimeTargetSwitcherProps) {
  // Derive what the header shows and which presses work from the state.
  const actions = availableTargetActions(state)
  const canSelect = actions.includes('select')
  const badge = phaseBadge[state.phase]
  const end = actions.map((a) => endLabel[a]).find(Boolean)
  const current = headerTarget(state)
  const currentDisplay = current && displayOf(current)
  const currentUri = (state.activeTarget ?? state.pendingTarget)?.uri

  // List the embedded core first, then the saved daemons.
  const rows: RuntimeTarget[] = [EMBEDDED_TARGET, ...state.savedTargets]

  return (
    <section
      aria-label="Runtime"
      className={cn(
        '@container/runtime flex min-w-0 flex-col gap-3',
        className,
      )}
    >
      <div className="flex flex-wrap items-center gap-x-2 gap-y-1">
        <div
          role="status"
          className="flex min-w-0 flex-1 basis-40 items-center gap-2"
        >
          <Badge variant={badge.variant}>{badge.label}</Badge>
          {currentDisplay && (
            <span className="min-w-0 truncate text-sm" title={current?.uri}>
              {currentDisplay.label}
            </span>
          )}
        </div>
        <div className="flex items-center gap-1">
          {actions.includes('retry') && state.lastError && (
            <Button
              size="xs"
              variant="outline"
              onClick={() =>
                onEvent(selectTargetEvent(state.lastError!.target))
              }
            >
              Retry
            </Button>
          )}
          {end && (
            <Button
              size="xs"
              variant="ghost"
              onClick={() => onEvent({ type: 'Disconnect' })}
            >
              {end}
            </Button>
          )}
        </div>
      </div>

      {state.lastError && (
        <p
          role={state.phase === 'error' ? 'alert' : undefined}
          className={cn(
            'text-xs leading-4 break-words',
            state.phase === 'error' ? 'text-error-text' : 'text-text-muted',
          )}
        >
          {state.lastError.message}
        </p>
      )}

      <ul aria-label="Runtimes" className="flex flex-col">
        {rows.map((target) => (
          <TargetRow
            key={target.uri}
            target={target}
            current={target.uri === currentUri}
            busy={
              state.phase === 'connecting' || state.phase === 'reconnecting'
            }
            canSelect={canSelect}
            onEvent={onEvent}
          />
        ))}
      </ul>

      <AddressForm canSelect={canSelect} onEvent={onEvent} />
    </section>
  )
}

// TargetRowProps configures a TargetRow.
interface TargetRowProps {
  target: RuntimeTarget
  // current is set on the attached, dialed or redialed target's row.
  current: boolean
  // busy is set while the current target is being dialed or redialed.
  busy: boolean
  canSelect: boolean
  onEvent: (event: RuntimeTargetUserEvent) => void
}

// TargetRow is one runtime in the list: its icon, name and address, a
// connect press, and a forget press for a saved daemon. The press cells keep
// fixed widths whether or not they hold a press, so presses line up down the
// list. The current row shows a spinner while dialing or redialing and no
// presses, since the header acts on it.
function TargetRow({
  target,
  current,
  busy,
  canSelect,
  onEvent,
}: TargetRowProps) {
  const display = displayOf(target)
  const Icon = kindIcon[target.kind]
  return (
    <li
      aria-current={current || undefined}
      className={cn(
        'flex min-h-10 items-center gap-2 py-1',
        'border-foreground/10 border-b last:border-b-0',
      )}
    >
      <Icon
        aria-hidden
        className={cn(
          'size-4 shrink-0',
          current ? 'text-foreground' : 'text-foreground-alt',
        )}
      />
      <span className="flex min-w-0 flex-1 flex-col">
        <span className="truncate text-sm leading-5" title={target.uri}>
          {display.label}
        </span>
        {display.detail && (
          <span className="text-text-muted truncate font-mono text-xs leading-4 @max-[18rem]/runtime:hidden">
            {display.detail}
          </span>
        )}
      </span>
      <span className="flex w-20 shrink-0 justify-end">
        {current ? (
          busy && (
            <LuLoaderCircle
              aria-hidden
              className="text-foreground-alt size-4 animate-spin motion-reduce:animate-none"
            />
          )
        ) : (
          <Button
            size="xs"
            variant="outline"
            className="w-full"
            disabled={!canSelect}
            aria-label={`Connect to ${display.label}`}
            onClick={() => onEvent(selectTargetEvent(target))}
          >
            Connect
          </Button>
        )}
      </span>
      <span className="flex w-6 shrink-0 justify-end">
        {target.kind !== 'embedded' && !current && (
          <Button
            size="iconXs"
            variant="ghost"
            aria-label={`Forget ${display.label}`}
            title="Forget"
            onClick={() => onEvent({ type: 'ForgetTarget', uri: target.uri })}
          >
            <LuX aria-hidden className="size-3.5" />
          </Button>
        )}
      </span>
    </li>
  )
}

// AddressFormProps configures an AddressForm.
interface AddressFormProps {
  canSelect: boolean
  onEvent: (event: RuntimeTargetUserEvent) => void
}

// AddressForm connects to a daemon at a typed address. Its press works only
// for an address parseTargetDisplay accepts, and the hint under the field
// says which schemes those are once the draft fails to parse.
function AddressForm({ canSelect, onEvent }: AddressFormProps) {
  const hintId = useId()
  const [draft, setDraft] = useState('')
  const parsed = parseTargetDisplay(draft)
  const invalid = draft.trim() !== '' && !parsed

  // submit selects the typed target and clears the field.
  const submit = (e: FormEvent) => {
    e.preventDefault()
    if (!parsed || !canSelect) return
    onEvent(selectTargetEvent(parsed.target))
    setDraft('')
  }

  return (
    <form onSubmit={submit} className="flex flex-col gap-1">
      <div className="flex items-center gap-2">
        <Input
          variant="configMono"
          aria-label="Runtime address"
          aria-invalid={invalid || undefined}
          aria-describedby={invalid ? hintId : undefined}
          placeholder="ssh://host, quic://peer, unix:///path"
          spellCheck={false}
          autoCapitalize="off"
          autoCorrect="off"
          value={draft}
          onChange={(e) => setDraft(e.target.value)}
          className="h-8 min-w-0 flex-1"
        />
        <Button
          type="submit"
          size="sm"
          variant="outline"
          disabled={!parsed || !canSelect}
        >
          Connect
        </Button>
      </div>
      {invalid && (
        <p id={hintId} className="text-error-text text-xs leading-4">
          Start with unix://, ssh:// or quic://.
        </p>
      )}
    </form>
  )
}

// MultiTargetWorkspaceSwitcherProps configures a MultiTargetWorkspaceSwitcher.
export interface MultiTargetWorkspaceSwitcherProps {
  state: MultiTargetWorkspaceState
  onEvent: (event: MultiTargetUserEvent) => void
  className?: string
}

// MultiTargetWorkspaceSwitcher manages multiple concurrently mounted runtimes
// (local unix:// + remote ssh:// and LAN quic://) per MultiTargetWorkspace.tla,
// surfacing each target's connection state, active read plane (Direct vs SRPC),
// focus control, and isolated unmount action.
export function MultiTargetWorkspaceSwitcher({
  state,
  onEvent,
  className,
}: MultiTargetWorkspaceSwitcherProps) {
  const mountedUris = new Set(state.mounted.map((m) => m.target.uri))
  const unmountedSaved = state.savedTargets.filter(
    (t) => !mountedUris.has(t.uri),
  )

  return (
    <section
      aria-label="Mounted runtimes"
      className={cn(
        '@container/runtime flex min-w-0 flex-col gap-3',
        className,
      )}
    >
      {state.lastError && (
        <p
          role="alert"
          className="text-error-text text-xs leading-4 break-words"
        >
          {state.lastError.message}
        </p>
      )}

      <ul aria-label="Active runtimes" className="flex flex-col">
        {state.mounted.map((entry) => (
          <MountedTargetRow
            key={entry.target.uri}
            entry={entry}
            focused={state.activeView === entry.target.uri}
            onEvent={onEvent}
          />
        ))}
        {unmountedSaved.map((target) => (
          <SavedTargetRow key={target.uri} target={target} onEvent={onEvent} />
        ))}
      </ul>

      <MountAddressForm onEvent={onEvent} />
    </section>
  )
}

// MountedTargetRow renders one concurrently mounted runtime with its read plane,
// connection badge, focus press, and unmount press.
function MountedTargetRow({
  entry,
  focused,
  onEvent,
}: {
  entry: MountedTarget
  focused: boolean
  onEvent: (event: MultiTargetUserEvent) => void
}) {
  const display = displayOf(entry.target)
  const Icon = kindIcon[entry.target.kind]
  const badge = phaseBadge[entry.phase]
  const plane = readPlaneLabel(entry.readPlane)
  const canFocus =
    !focused && (entry.phase === 'attached' || entry.phase === 'reconnecting')

  return (
    <li
      aria-current={focused || undefined}
      className="border-foreground/10 flex min-h-10 flex-wrap items-center gap-2 border-b py-1 last:border-b-0"
    >
      <Icon
        aria-hidden
        className={cn(
          'size-4 shrink-0',
          focused ? 'text-foreground' : 'text-foreground-alt',
        )}
      />
      <span className="flex min-w-0 flex-1 flex-col">
        <span className="truncate text-sm leading-5" title={entry.target.uri}>
          {display.label}
        </span>
        {display.detail && (
          <span className="text-text-muted truncate font-mono text-xs leading-4 @max-[18rem]/runtime:hidden">
            {display.detail}
          </span>
        )}
        {entry.lastError && (
          <span className="text-error-text truncate text-xs leading-4">
            {entry.lastError}
          </span>
        )}
      </span>
      <span className="flex shrink-0 items-center gap-1">
        <Badge variant={badge.variant}>{badge.label}</Badge>
        {plane && (
          <Badge variant={plane === 'Direct' ? 'success' : 'muted'}>
            {plane}
          </Badge>
        )}
      </span>
      <span className="flex w-20 shrink-0 justify-end">
        {focused ? (
          <Badge variant="outline">Focused</Badge>
        ) : canFocus ? (
          <Button
            size="xs"
            variant="outline"
            className="w-full"
            aria-label={`Focus ${display.label}`}
            onClick={() =>
              onEvent({ type: 'FocusTarget', uri: entry.target.uri })
            }
          >
            Focus
          </Button>
        ) : (
          <LuLoaderCircle
            aria-hidden
            className="text-foreground-alt size-4 animate-spin motion-reduce:animate-none"
          />
        )}
      </span>
      <span className="flex w-6 shrink-0 justify-end">
        <Button
          size="iconXs"
          variant="ghost"
          aria-label={`Unmount ${display.label}`}
          title="Unmount"
          onClick={() =>
            onEvent({ type: 'UnmountTarget', uri: entry.target.uri })
          }
        >
          <LuX aria-hidden className="size-3.5" />
        </Button>
      </span>
    </li>
  )
}

// SavedTargetRow renders a saved unmounted runtime with Mount and Forget controls.
function SavedTargetRow({
  target,
  onEvent,
}: {
  target: ExternalTarget
  onEvent: (event: MultiTargetUserEvent) => void
}) {
  const display = displayOf(target)
  const Icon = kindIcon[target.kind]
  return (
    <li className="border-foreground/10 flex min-h-10 items-center gap-2 border-b py-1 last:border-b-0">
      <Icon aria-hidden className="text-foreground-alt size-4 shrink-0" />
      <span className="flex min-w-0 flex-1 flex-col">
        <span className="truncate text-sm leading-5" title={target.uri}>
          {display.label}
        </span>
        {display.detail && (
          <span className="text-text-muted truncate font-mono text-xs leading-4 @max-[18rem]/runtime:hidden">
            {display.detail}
          </span>
        )}
      </span>
      <span className="flex w-20 shrink-0 justify-end">
        <Button
          size="xs"
          variant="outline"
          className="w-full"
          aria-label={`Mount ${display.label}`}
          onClick={() => onEvent({ type: 'MountTarget', target })}
        >
          Mount
        </Button>
      </span>
      <span className="flex w-6 shrink-0 justify-end">
        <Button
          size="iconXs"
          variant="ghost"
          aria-label={`Forget ${display.label}`}
          title="Forget"
          onClick={() => onEvent({ type: 'ForgetTarget', uri: target.uri })}
        >
          <LuX aria-hidden className="size-3.5" />
        </Button>
      </span>
    </li>
  )
}

// MountAddressForm mounts an additional external runtime target concurrently.
function MountAddressForm({
  onEvent,
}: {
  onEvent: (event: MultiTargetUserEvent) => void
}) {
  const hintId = useId()
  const [draft, setDraft] = useState('')
  const parsed = parseTargetDisplay(draft)
  const validExternal = parsed !== null && isExternalTarget(parsed.target)
  const invalid = draft.trim() !== '' && !validExternal

  const submit = (e: FormEvent) => {
    e.preventDefault()
    if (!parsed || !isExternalTarget(parsed.target)) return
    onEvent({ type: 'MountTarget', target: parsed.target })
    setDraft('')
  }

  return (
    <form onSubmit={submit} className="flex flex-col gap-1">
      <div className="flex items-center gap-2">
        <Input
          variant="configMono"
          aria-label="Mount runtime address"
          aria-invalid={invalid || undefined}
          aria-describedby={invalid ? hintId : undefined}
          placeholder="ssh://host, quic://peer@host:port, unix:///path"
          spellCheck={false}
          autoCapitalize="off"
          autoCorrect="off"
          value={draft}
          onChange={(e) => setDraft(e.target.value)}
          className="h-8 min-w-0 flex-1"
        />
        <Button
          type="submit"
          size="sm"
          variant="outline"
          disabled={!validExternal}
        >
          Mount
        </Button>
      </div>
      {invalid && (
        <p id={hintId} className="text-error-text text-xs leading-4">
          Start with unix://, ssh:// or quic://.
        </p>
      )}
    </form>
  )
}
