import { useReducer, useRef } from 'react'
import { LuKeyRound } from 'react-icons/lu'

import { useResourceValue } from '@aptre/bldr-sdk/hooks/useResource.js'
import type { CreateRecoverySharesResponse } from '@s4wave/sdk/space/space.pb.js'
import { ViewerNotice } from '@s4wave/web/object/ViewerNotice.js'
import { SpaceContext } from '@s4wave/web/contexts/resource-contexts.js'
import { Button } from '@s4wave/web/ui/button.js'
import { CopyButton } from '@s4wave/web/ui/CopyButton.js'
import { DashboardButton } from '@s4wave/web/ui/DashboardButton.js'
import {
  Dialog,
  DialogContent,
  DialogDescription,
  DialogFooter,
  DialogHeader,
  DialogTitle,
} from '@s4wave/web/ui/dialog.js'
import { toast } from '@s4wave/web/ui/toast.js'

// TypedShare is one field the owner types a share into.
interface TypedShare {
  id: string
  value: string
}

// CheckFields hold the shares and what the owner typed back.
interface CheckFields {
  offer: CreateRecoverySharesResponse
  typed: TypedShare[]
  problem: string
}

// HandoutState is where the owner is between asking for shares and the Space
// using them. The shares live only here, and closing drops them.
type HandoutState =
  | { phase: 'closed' }
  | { phase: 'creating' }
  | { phase: 'failed'; message: string }
  | { phase: 'saving'; offer: CreateRecoverySharesResponse }
  | ({ phase: 'checking' } & CheckFields)
  | ({ phase: 'confirming' } & CheckFields)

type HandoutAction =
  | { type: 'create' }
  | { type: 'created'; offer: CreateRecoverySharesResponse }
  | { type: 'create_failed'; message: string }
  | { type: 'check' }
  | { type: 'back' }
  | { type: 'type'; id: string; value: string }
  | { type: 'confirm' }
  | { type: 'refused'; problem: string }
  | { type: 'close' }

// handoutReducer moves the owner from seeing the shares to proving they kept a
// copy. An answer that arrives after the owner closed the dialog changes
// nothing.
function handoutReducer(
  state: HandoutState,
  action: HandoutAction,
): HandoutState {
  switch (action.type) {
    case 'create':
      return { phase: 'creating' }
    case 'created':
      return state.phase === 'creating'
        ? { phase: 'saving', offer: action.offer }
        : state
    case 'create_failed':
      return state.phase === 'creating'
        ? { phase: 'failed', message: action.message }
        : state
    case 'check':
      return state.phase === 'saving'
        ? {
            phase: 'checking',
            offer: state.offer,
            typed: Array.from(
              { length: state.offer.sharesNeeded || 2 },
              (_, i) => ({ id: `saved-share-${i + 1}`, value: '' }),
            ),
            problem: '',
          }
        : state
    case 'back':
      return state.phase === 'checking'
        ? { phase: 'saving', offer: state.offer }
        : state
    case 'type':
      return state.phase === 'checking'
        ? {
            ...state,
            typed: state.typed.map((share) =>
              share.id === action.id
                ? { ...share, value: action.value }
                : share,
            ),
            problem: '',
          }
        : state
    case 'confirm':
      return state.phase === 'checking'
        ? { ...state, phase: 'confirming', problem: '' }
        : state
    case 'refused':
      return state.phase === 'confirming'
        ? { ...state, phase: 'checking', problem: action.problem }
        : state
    case 'close':
      return { phase: 'closed' }
  }
}

// RecoverySharesButtonProps are the props of a RecoverySharesButton.
interface RecoverySharesButtonProps {
  // replacing is set when somebody already holds shares, which new ones
  // replace.
  replacing: boolean
}

// RecoverySharesButton gives the owner new recovery shares and asks for some
// back before the Space uses them. Nothing changes until then, and the shares
// are never kept in browser storage.
export function RecoverySharesButton({ replacing }: RecoverySharesButtonProps) {
  const space = useResourceValue(SpaceContext.useContext())
  const [state, dispatch] = useReducer(handoutReducer, { phase: 'closed' })

  // Only the latest request may answer. One the owner closed can still end
  // after they ask again.
  const latestRequest = useRef(0)
  const create = async () => {
    if (!space) return
    const request = ++latestRequest.current
    dispatch({ type: 'create' })
    try {
      const offer = await space.createRecoveryShares()
      if (request === latestRequest.current)
        dispatch({ type: 'created', offer })
    } catch (err) {
      if (request === latestRequest.current)
        dispatch({ type: 'create_failed', message: errorText(err) })
    }
  }

  const confirm = async () => {
    if (!space || state.phase !== 'checking') return
    dispatch({ type: 'confirm' })
    try {
      const resp = await space.confirmRecoveryShares({
        envelope: state.offer.envelope,
        shares: state.typed.map((share) => share.value),
      })
      if (!resp.accepted) {
        dispatch({
          type: 'refused',
          problem: "Those shares don't match. Check your copies.",
        })
        return
      }
      dispatch({ type: 'close' })
      if (resp.awaitingGroup) {
        toast.info('Waiting for the group', {
          description: 'Your shares work once enough members agree.',
        })
      } else {
        toast.info('Recovery is set up')
      }
    } catch (err) {
      dispatch({
        type: 'refused',
        problem: `Couldn't set up recovery. ${errorText(err)}`,
      })
    }
  }

  return (
    <>
      <DashboardButton
        icon={<LuKeyRound aria-hidden className="size-3.5" />}
        onClick={() => void create()}
        disabled={!space}
        className="ml-auto shrink-0"
      >
        {replacing ? 'Replace shares' : 'Get recovery shares'}
      </DashboardButton>
      {/* Mounted only while open, so closing never shows an emptied step. */}
      {state.phase !== 'closed' && (
        <Dialog
          open
          onOpenChange={(open) => {
            // A change on its way to the Space cannot be taken back.
            if (!open && state.phase !== 'confirming')
              dispatch({ type: 'close' })
          }}
        >
          <DialogContent>
            {state.phase === 'checking' || state.phase === 'confirming' ? (
              <CheckStep
                typed={state.typed}
                problem={state.problem}
                confirming={state.phase === 'confirming'}
                onType={(id, value) => dispatch({ type: 'type', id, value })}
                onBack={() => dispatch({ type: 'back' })}
                onConfirm={() => void confirm()}
              />
            ) : (
              <SaveStep
                state={state}
                replacing={replacing}
                onNext={() => dispatch({ type: 'check' })}
                onRetry={() => void create()}
              />
            )}
          </DialogContent>
        </Dialog>
      )}
    </>
  )
}

// SaveStepProps are the props of a SaveStep.
interface SaveStepProps {
  state: Exclude<HandoutState, { phase: 'closed' | 'checking' | 'confirming' }>
  replacing: boolean
  onNext: () => void
  onRetry: () => void
}

// SaveStep shows the shares for the owner to copy.
function SaveStep({ state, replacing, onNext, onRetry }: SaveStepProps) {
  const offer = state.phase === 'saving' ? state.offer : null
  const shares = offer?.shares ?? []
  return (
    <>
      <DialogHeader>
        <DialogTitle>Save your recovery shares</DialogTitle>
        <DialogDescription>
          Any {offer?.sharesNeeded || 2} of these take control of the Space.
          Keep each one in a different place, off this device. You can't see
          them again.
          {replacing && ' Your current shares stop working once you confirm.'}
        </DialogDescription>
      </DialogHeader>
      {state.phase === 'failed' ? (
        <ViewerNotice
          testId="recovery-shares-error"
          role="alert"
          tone="alert"
          actions={
            <Button variant="outline" size="xs" onClick={onRetry}>
              Try again
            </Button>
          }
        >
          Couldn't make the shares. {state.message}
        </ViewerNotice>
      ) : (
        <ol className="border-foreground/10 divide-foreground/8 min-h-52 min-w-0 divide-y rounded-md border">
          {shares.map((share, i) => (
            <li
              key={share}
              className="flex min-w-0 items-start gap-2 px-3 py-2"
            >
              <div className="min-w-0 flex-1">
                <div className="text-foreground-alt text-xs select-none">
                  Share {i + 1}
                </div>
                <code className="text-foreground mt-0.5 block font-mono text-xs leading-relaxed break-all select-all">
                  {share}
                </code>
              </div>
              <CopyButton text={share} label={`Copy share ${i + 1}`} />
            </li>
          ))}
        </ol>
      )}
      <DialogFooter>
        <Button size="sm" onClick={onNext} disabled={!offer}>
          I saved them
        </Button>
      </DialogFooter>
    </>
  )
}

// CheckStepProps are the props of a CheckStep.
interface CheckStepProps {
  typed: TypedShare[]
  problem: string
  confirming: boolean
  onType: (id: string, value: string) => void
  onBack: () => void
  onConfirm: () => void
}

// CheckStep asks for shares from the owner's copies. The fields are plain text
// so that no password manager offers to keep the shares together.
function CheckStep({
  typed,
  problem,
  confirming,
  onType,
  onBack,
  onConfirm,
}: CheckStepProps) {
  const complete = typed.every((share) => share.value.trim() !== '')
  return (
    <form
      className="contents"
      autoComplete="off"
      onSubmit={(event) => {
        event.preventDefault()
        if (complete && !confirming) onConfirm()
      }}
    >
      <DialogHeader>
        <DialogTitle>Check your copies</DialogTitle>
        <DialogDescription>
          Paste {typed.length} different shares from where you saved them.
        </DialogDescription>
      </DialogHeader>
      <div className="min-w-0 space-y-2">
        {typed.map((share, i) => (
          <label
            key={share.id}
            className="text-foreground-alt block space-y-1 text-xs"
          >
            <span className="block">Saved share {i + 1}</span>
            <input
              type="text"
              autoComplete="off"
              autoCapitalize="none"
              autoCorrect="off"
              spellCheck={false}
              value={share.value}
              disabled={confirming}
              placeholder="SWREC1-..."
              onChange={(event) => onType(share.id, event.target.value)}
              className="border-foreground/15 bg-background text-foreground w-full min-w-0 rounded-md border px-2.5 py-1.5 font-mono text-xs"
            />
          </label>
        ))}
        {problem && (
          <ViewerNotice
            testId="recovery-shares-problem"
            role="alert"
            tone="alert"
          >
            {problem}
          </ViewerNotice>
        )}
      </div>
      <DialogFooter>
        <Button
          type="button"
          size="sm"
          variant="ghost"
          onClick={onBack}
          disabled={confirming}
        >
          Back
        </Button>
        <Button type="submit" size="sm" disabled={!complete || confirming}>
          {confirming ? 'Confirming…' : 'Confirm'}
        </Button>
      </DialogFooter>
    </form>
  )
}

// errorText returns the words of a thrown value.
function errorText(err: unknown): string {
  return err instanceof Error ? err.message : String(err)
}
