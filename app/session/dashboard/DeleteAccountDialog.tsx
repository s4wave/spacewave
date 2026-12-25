import { useReducer, useState } from 'react'

import {
  Dialog,
  DialogContent,
  DialogDescription,
  DialogFooter,
  DialogHeader,
  DialogTitle,
} from '@s4wave/web/ui/dialog.js'
import { cn } from '@s4wave/web/style/utils.js'

import { TypedConfirmField } from './TypedConfirmField.js'

export interface DeleteAccountDialogProps {
  open: boolean
  onOpenChange: (open: boolean) => void
  isCloud: boolean
  // accountName is the name of the account the dialog deletes.
  accountName: string
  // spaceNames lists the Spaces deleted with a local account, or null while
  // the list loads.
  spaceNames: string[] | null
  // onConfirm performs the delete. A rejection moves the dialog to the failed
  // state, where the person can retry.
  onConfirm: () => Promise<void>
  // onDone runs once onConfirm resolves. The caller leaves the deleted
  // session's view; the dialog does not close itself.
  onDone: () => void
}

// ConfirmStep is the step of the confirmation flow before the delete starts.
type ConfirmStep = 'warning' | 'confirm' | 'final'

// DeleteState is the dialog's state machine:
// confirming -> deleting -> deleted, or deleting -> failed -> deleting.
type DeleteState =
  | { phase: 'confirming'; step: ConfirmStep; typed: string }
  | { phase: 'deleting' }
  | { phase: 'deleted' }
  | { phase: 'failed'; error: string }

type DeleteEvent =
  | { type: 'reset' }
  | { type: 'review' }
  | { type: 'type'; value: string }
  | { type: 'confirm' }
  | { type: 'back' }
  | { type: 'start' }
  | { type: 'succeed' }
  | { type: 'fail'; error: string }

const confirmPhrase = 'DELETE'

const initialState: DeleteState = {
  phase: 'confirming',
  step: 'warning',
  typed: '',
}

// reduce applies an event to the delete state. Events that do not apply to
// the current state leave it unchanged.
function reduce(state: DeleteState, event: DeleteEvent): DeleteState {
  switch (event.type) {
    case 'reset':
      return state.phase === 'deleting' ? state : initialState
    case 'review':
      if (state.phase !== 'confirming' || state.step !== 'warning') return state
      return { ...state, step: 'confirm' }
    case 'type':
      if (state.phase !== 'confirming' || state.step !== 'confirm') return state
      return { ...state, typed: event.value }
    case 'confirm':
      if (state.phase !== 'confirming' || state.step !== 'confirm') return state
      if (state.typed !== confirmPhrase) return state
      return { ...state, step: 'final' }
    case 'back':
      if (state.phase !== 'confirming') return state
      if (state.step === 'final') return { ...state, step: 'confirm' }
      return initialState
    case 'start':
      if (state.phase === 'failed') return { phase: 'deleting' }
      if (state.phase !== 'confirming' || state.step !== 'final') return state
      return { phase: 'deleting' }
    case 'succeed':
      return state.phase === 'deleting' ? { phase: 'deleted' } : state
    case 'fail':
      return state.phase === 'deleting'
        ? { phase: 'failed', error: event.error }
        : state
  }
}

const quietButton =
  'text-foreground-alt hover:text-foreground rounded-md px-4 py-2 text-sm transition-colors disabled:cursor-not-allowed disabled:opacity-50'
const destructiveButton = cn(
  'rounded-md border px-4 py-2 text-sm transition-all',
  'border-destructive/30 bg-destructive/10 text-destructive hover:bg-destructive/20',
  'disabled:cursor-not-allowed disabled:opacity-50',
)
const destructiveStrongButton = cn(
  'rounded-md border px-4 py-2 text-sm transition-all',
  'border-destructive bg-destructive/20 text-destructive hover:bg-destructive/30',
  'disabled:cursor-not-allowed disabled:opacity-50',
)

// DeleteAccountDialog confirms and runs an account or local data delete.
export function DeleteAccountDialog({
  open,
  onOpenChange,
  isCloud,
  accountName,
  spaceNames,
  onConfirm,
  onDone,
}: DeleteAccountDialogProps) {
  const [state, dispatch] = useReducer(reduce, initialState)
  const busy = state.phase === 'deleting' || state.phase === 'deleted'

  // Each opening starts a fresh confirmation.
  const [wasOpen, setWasOpen] = useState(open)
  if (open !== wasOpen) {
    setWasOpen(open)
    if (open) dispatch({ type: 'reset' })
  }

  const handleOpenChange = (next: boolean) => {
    // The delete cannot be cancelled once it starts.
    if (!next && busy) return
    onOpenChange(next)
  }

  const runDelete = async () => {
    dispatch({ type: 'start' })
    try {
      await onConfirm()
    } catch (err) {
      dispatch({
        type: 'fail',
        error: err instanceof Error ? err.message : 'Delete failed',
      })
      return
    }
    dispatch({ type: 'succeed' })
    onDone()
  }

  const cancel = () => handleOpenChange(false)

  return (
    <Dialog open={open} onOpenChange={handleOpenChange}>
      <DialogContent>
        <DialogHeader>
          <DialogTitle>
            {isCloud ? 'Delete Account' : `Delete ${accountName}?`}
          </DialogTitle>
          {state.phase === 'confirming' && state.step === 'warning' && (
            <DialogDescription>
              {isCloud
                ? 'Deleting your cloud account requires extra verification. You will confirm by email code or from account.spacewave.app, billing will finalize immediately, and a 24-hour undo window will begin.'
                : 'This deletes the account and its Spaces from this device. Your other accounts stay.'}
            </DialogDescription>
          )}
        </DialogHeader>
        {!isCloud &&
          state.phase === 'confirming' &&
          state.step === 'warning' && <DeletedSpaces names={spaceNames} />}
        <DeleteDialogBody
          state={state}
          isCloud={isCloud}
          accountName={accountName}
          dispatch={dispatch}
          onCancel={cancel}
          onDelete={() => void runDelete()}
        />
      </DialogContent>
    </Dialog>
  )
}

// DeletedSpaces lists the Spaces a local account's delete removes.
function DeletedSpaces({ names }: { names: string[] | null }) {
  if (!names) {
    return <p className="text-foreground-alt text-xs">Listing its Spaces…</p>
  }
  if (names.length === 0) {
    return <p className="text-foreground-alt text-xs">It has no Spaces.</p>
  }
  return (
    <ul
      aria-label="Spaces that will be deleted"
      className="border-foreground/10 divide-foreground/6 max-h-40 divide-y overflow-y-auto rounded-md border"
    >
      {names.map((name, index) => (
        <li
          // Two Spaces can share a name, and the list never reorders in place.
          // oxlint-disable-next-line react-doctor/no-array-index-as-key
          key={index}
          className="text-foreground truncate px-3 py-2 text-xs"
        >
          {name}
        </li>
      ))}
    </ul>
  )
}

interface DeleteDialogBodyProps {
  state: DeleteState
  isCloud: boolean
  accountName: string
  dispatch: (event: DeleteEvent) => void
  onCancel: () => void
  onDelete: () => void
}

// DeleteDialogBody renders the controls for the current state.
function DeleteDialogBody({
  state,
  isCloud,
  accountName,
  dispatch,
  onCancel,
  onDelete,
}: DeleteDialogBodyProps) {
  if (state.phase === 'failed') {
    return (
      <FailedStep error={state.error} onCancel={onCancel} onRetry={onDelete} />
    )
  }
  if (state.phase === 'confirming' && state.step === 'warning') {
    return (
      <DialogFooter>
        <button type="button" onClick={onCancel} className={quietButton}>
          Cancel
        </button>
        <button
          type="button"
          onClick={() => dispatch({ type: 'review' })}
          className={destructiveButton}
        >
          Continue
        </button>
      </DialogFooter>
    )
  }
  if (state.phase === 'confirming' && state.step === 'confirm') {
    return <TypeConfirmStep typed={state.typed} dispatch={dispatch} />
  }
  return (
    <FinalStep
      isCloud={isCloud}
      accountName={accountName}
      busy={state.phase !== 'confirming'}
      onBack={() => dispatch({ type: 'back' })}
      onDelete={onDelete}
    />
  )
}

// TypeConfirmStep asks the person to type the confirmation phrase.
function TypeConfirmStep({
  typed,
  dispatch,
}: {
  typed: string
  dispatch: (event: DeleteEvent) => void
}) {
  const matches = typed === confirmPhrase
  return (
    <>
      <TypedConfirmField
        label={
          <>
            Type{' '}
            <span className="text-destructive font-medium">
              {confirmPhrase}
            </span>{' '}
            to confirm
          </>
        }
        value={typed}
        onChange={(value) => dispatch({ type: 'type', value })}
        placeholder={confirmPhrase}
        canSubmit={matches}
        onSubmit={() => dispatch({ type: 'confirm' })}
      />
      <DialogFooter>
        <button
          type="button"
          onClick={() => dispatch({ type: 'back' })}
          className={quietButton}
        >
          Back
        </button>
        <button
          type="button"
          disabled={!matches}
          onClick={() => dispatch({ type: 'confirm' })}
          className={destructiveButton}
        >
          Confirm
        </button>
      </DialogFooter>
    </>
  )
}

// FinalStep starts the delete, and shows it running until the caller leaves.
function FinalStep({
  isCloud,
  accountName,
  busy,
  onBack,
  onDelete,
}: {
  isCloud: boolean
  accountName: string
  busy: boolean
  onBack: () => void
  onDelete: () => void
}) {
  const label = isCloud ? 'Continue to Delete Flow' : `Delete ${accountName}`
  return (
    <>
      <p className="text-destructive text-sm">
        {isCloud
          ? 'Continue to the delete confirmation screen to send the email code and finalize the 24-hour delete countdown.'
          : 'You cannot undo this.'}
      </p>
      <DialogFooter>
        <button
          type="button"
          onClick={onBack}
          disabled={busy}
          className={quietButton}
        >
          Back
        </button>
        <button
          type="button"
          onClick={onDelete}
          disabled={busy}
          className={destructiveStrongButton}
        >
          {busy ? 'Deleting…' : label}
        </button>
      </DialogFooter>
    </>
  )
}

// FailedStep shows why the delete failed and offers a retry.
function FailedStep({
  error,
  onCancel,
  onRetry,
}: {
  error: string
  onCancel: () => void
  onRetry: () => void
}) {
  return (
    <>
      <p role="alert" className="text-destructive text-sm">
        Delete failed: {error}
      </p>
      <DialogFooter>
        <button type="button" onClick={onCancel} className={quietButton}>
          Cancel
        </button>
        <button
          type="button"
          onClick={onRetry}
          className={destructiveStrongButton}
        >
          Try again
        </button>
      </DialogFooter>
    </>
  )
}
