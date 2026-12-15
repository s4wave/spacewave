import { LuArrowLeft, LuX } from 'react-icons/lu'
import { useCallback, useReducer } from 'react'

import { Button } from '@s4wave/web/ui/button.js'
import { Input } from '@s4wave/web/ui/input.js'

import { chatFailure, senderLabel } from './chat-copy.js'

// ModeratorsPanelProps configures the moderators panel of one channel.
interface ModeratorsPanelProps {
  // moderators are the person IDs the channel lists, sorted, undefined while
  // the channel info loads.
  moderators: readonly string[] | undefined
  // canManage reports that the reader owns the Space and may change the list.
  canManage: boolean
  // candidates are the people an owner may add, without current moderators.
  candidates: readonly string[]
  // selfPersonId is the reader's person ID, empty when unknown.
  selfPersonId: string
  // onUpdate adds and removes people in one change.
  onUpdate: (add: string[], remove: string[]) => Promise<void>
  // onClose returns to the channel.
  onClose: () => void
}

// ModeratorsState is the panel's add field and the change in flight.
interface ModeratorsState {
  // draft is the person ID typed into the add field.
  draft: string
  // pending is the person whose change is in flight, null with none.
  pending: string | null
  // error explains the last change that failed, null after a success.
  error: string | null
}

// ModeratorsEvent is one change to the panel's state.
type ModeratorsEvent =
  | { kind: 'draft'; text: string }
  | { kind: 'start'; person: string }
  | { kind: 'done'; clearDraft: boolean }
  | { kind: 'fail'; error: string }

const initialModeratorsState: ModeratorsState = {
  draft: '',
  pending: null,
  error: null,
}

// reduceModerators applies one event to the panel's state.
function reduceModerators(
  state: ModeratorsState,
  event: ModeratorsEvent,
): ModeratorsState {
  switch (event.kind) {
    case 'draft':
      return { ...state, draft: event.text }
    case 'start':
      return { ...state, pending: event.person, error: null }
    case 'done':
      return {
        ...state,
        pending: null,
        draft: event.clearDraft ? '' : state.draft,
      }
    case 'fail':
      return { ...state, pending: null, error: event.error }
  }
}

/**
 * ModeratorsPanel lists the people who may remove any message in the
 * channel. A Space owner adds and removes them; everyone else reads the
 * list. An owner is not a moderator until listed. Like the thread panel, it
 * covers a narrow channel with a back button and sits beside a wide one.
 */
export function ModeratorsPanel({
  moderators,
  canManage,
  candidates,
  selfPersonId,
  onUpdate,
  onClose,
}: ModeratorsPanelProps) {
  const [state, dispatch] = useReducer(reduceModerators, initialModeratorsState)
  const busy = state.pending !== null

  // Send one change for one person and report how it went.
  const change = useCallback(
    async (person: string, add: boolean, clearDraft: boolean) => {
      dispatch({ kind: 'start', person })
      try {
        await onUpdate(add ? [person] : [], add ? [] : [person])
        dispatch({ kind: 'done', clearDraft })
      } catch (err) {
        const lead = add
          ? `Couldn't add ${senderLabel(person)}`
          : `Couldn't remove ${senderLabel(person)}`
        dispatch({ kind: 'fail', error: chatFailure(lead, err) })
      }
    },
    [onUpdate],
  )

  // Add the typed person ID.
  const draft = state.draft.trim()
  const handleSubmit = useCallback(
    (event: React.FormEvent<HTMLFormElement>) => {
      event.preventDefault()
      if (!draft || busy) return
      void change(draft, true, true)
    },
    [busy, change, draft],
  )

  // Close the panel on Escape from anywhere inside it.
  const handleKeyDown = useCallback(
    (event: React.KeyboardEvent<HTMLElement>) => {
      if (event.key !== 'Escape' || event.defaultPrevented) return
      event.preventDefault()
      onClose()
    },
    [onClose],
  )

  const listed = moderators ?? []
  return (
    <aside
      aria-label="Moderators"
      onKeyDown={handleKeyDown}
      className="bg-background-primary border-foreground/10 absolute inset-0 z-10 flex min-h-0 min-w-0 flex-col @3xl:static @3xl:z-auto @3xl:w-96 @3xl:shrink-0 @3xl:border-l"
    >
      <header className="border-foreground/10 flex min-w-0 shrink-0 items-center gap-2 border-b px-2 py-1.5">
        <button
          type="button"
          aria-label="Back to channel"
          onClick={onClose}
          className="text-foreground-alt hover:bg-foreground/5 focus-visible:ring-primary flex size-11 shrink-0 items-center justify-center rounded-sm outline-none focus-visible:ring-2 @3xl:hidden"
        >
          <LuArrowLeft className="size-4" aria-hidden="true" />
        </button>
        <div className="min-w-0 flex-1 px-1">
          <h2 className="text-foreground truncate text-sm font-semibold">
            Moderators
          </h2>
          <p className="text-muted-foreground truncate text-xs">
            Moderators can remove any message here.
          </p>
        </div>
        <button
          type="button"
          aria-label="Close moderators"
          onClick={onClose}
          className="text-foreground-alt hover:bg-foreground/5 focus-visible:ring-primary hidden size-9 shrink-0 items-center justify-center rounded-sm outline-none focus-visible:ring-2 @3xl:flex"
        >
          <LuX className="size-4" aria-hidden="true" />
        </button>
      </header>
      <div className="flex min-h-0 min-w-0 flex-1 flex-col gap-4 overflow-y-auto p-3">
        <p className="text-muted-foreground text-xs">
          {canManage
            ? 'As a Space owner you choose the moderators. Owners are not moderators until listed.'
            : 'Only a Space owner can change this list.'}
        </p>
        {state.error ? (
          <p role="alert" className="text-destructive text-xs break-words">
            {state.error}
          </p>
        ) : null}
        <section aria-label="Current moderators" className="min-w-0">
          <h3 className="text-foreground-alt mb-1 text-xs font-medium">
            Current moderators
          </h3>
          {moderators === undefined ? (
            <p className="text-muted-foreground text-xs">Loading…</p>
          ) : listed.length === 0 ? (
            <p className="text-muted-foreground text-xs">No moderators yet.</p>
          ) : (
            <ul className="flex min-w-0 flex-col">
              {listed.map((person) => (
                <PersonRow
                  key={person}
                  person={person}
                  self={person === selfPersonId}
                  action={canManage ? 'Remove' : undefined}
                  busy={busy}
                  pending={state.pending === person}
                  onAction={() => void change(person, false, false)}
                />
              ))}
            </ul>
          )}
        </section>
        {canManage ? (
          <section aria-label="Add a moderator" className="min-w-0">
            <h3 className="text-foreground-alt mb-1 text-xs font-medium">
              Add a moderator
            </h3>
            {candidates.length > 0 ? (
              <ul className="mb-2 flex min-w-0 flex-col">
                {candidates.map((person) => (
                  <PersonRow
                    key={person}
                    person={person}
                    self={person === selfPersonId}
                    action="Add"
                    busy={busy}
                    pending={state.pending === person}
                    onAction={() => void change(person, true, false)}
                  />
                ))}
              </ul>
            ) : null}
            <form
              onSubmit={handleSubmit}
              className="flex min-w-0 items-center gap-2"
            >
              <Input
                aria-label="Person ID"
                placeholder="Person ID"
                value={state.draft}
                onChange={(event) =>
                  dispatch({ kind: 'draft', text: event.target.value })
                }
                className="h-11 min-w-0 flex-1 @3xl:h-8"
              />
              <Button
                type="submit"
                variant="outline"
                size="sm"
                disabled={!draft || busy}
                className="h-11 shrink-0 @3xl:h-8"
              >
                Add
              </Button>
            </form>
          </section>
        ) : null}
      </div>
    </aside>
  )
}

// PersonRow shows one person and, for an owner, the press that changes them.
function PersonRow({
  person,
  self,
  action,
  busy,
  pending,
  onAction,
}: {
  person: string
  self: boolean
  action: 'Add' | 'Remove' | undefined
  busy: boolean
  pending: boolean
  onAction: () => void
}) {
  const label = senderLabel(person)
  return (
    <li className="flex min-w-0 items-center gap-2 py-1">
      <span
        className="text-foreground min-w-0 flex-1 truncate font-mono text-xs"
        title={person}
      >
        {label}
        {self ? (
          <span className="text-muted-foreground font-sans"> (you)</span>
        ) : null}
      </span>
      {action ? (
        <Button
          type="button"
          variant={action === 'Remove' ? 'destructiveOutline' : 'outline'}
          size="sm"
          disabled={busy}
          aria-label={`${action} ${label}`}
          onClick={onAction}
          className="h-11 shrink-0 @3xl:h-8"
        >
          {pending ? (action === 'Add' ? 'Adding…' : 'Removing…') : action}
        </Button>
      ) : null}
    </li>
  )
}
