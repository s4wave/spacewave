import {
  useCallback,
  useEffect,
  useReducer,
  useRef,
  useState,
  type ComponentProps,
  type ReactNode,
} from 'react'

import { Spinner } from '@s4wave/web/ui/loading/Spinner.js'
import { toast } from '@s4wave/web/ui/toast.js'

import { SOInviteMessage } from '@s4wave/core/sobject/sobject.pb.js'
import {
  JoinSpaceViaInviteResult,
  type JoinSpaceViaInviteResponse,
} from '@s4wave/sdk/session/session.pb.js'
import type { Session } from '@s4wave/sdk/session/session.js'
import { useResourceValue } from '@aptre/bldr-sdk/hooks/useResource.js'
import { useSessionInfo } from '@s4wave/web/hooks/useSessionInfo.js'
import { SessionContext } from '@s4wave/web/contexts/resource-contexts.js'
import { CardButton } from '@s4wave/web/ui/CardButton.js'
import { Field } from '@s4wave/web/ui/Field.js'
import { FactList, FactRow } from '@s4wave/web/ui/FactList.js'
import {
  Dialog,
  DialogContent,
  DialogHeader,
  DialogTitle,
} from '@s4wave/web/ui/dialog.js'

import { base58Decode } from '@s4wave/app/provider/spacewave/keypair-utils.js'
import { BEARER_INVITE_PREFIX } from '@s4wave/app/routes/pendingRoute.js'
import { mountSpace } from '@s4wave/app/space/space.js'

import {
  initialJoinState,
  joinTitle,
  joinReducer,
  type JoinAction,
  type JoinState,
} from './join-state.js'

export interface JoinSpaceDialogProps {
  open: boolean
  onOpenChange: (open: boolean) => void
  onAccepted: (sharedObjectId: string) => void
  initialCode?: string
}

/**
 * joinResultAction maps the join response to the state transition for it. An
 * accepted join also starts the optional whole-Space download.
 */
function joinResultAction(
  session: Session,
  resp: JoinSpaceViaInviteResponse,
  backfill: boolean,
): JoinAction {
  switch (
    resp.result ??
    JoinSpaceViaInviteResult.JoinSpaceViaInviteResult_UNSPECIFIED
  ) {
    case JoinSpaceViaInviteResult.JoinSpaceViaInviteResult_ACCEPTED: {
      const sharedObjectId = resp.sharedObjectId?.trim()
      if (!sharedObjectId) {
        throw new Error('Accepted invite did not return a shared Space')
      }
      if (backfill) void backfillJoinedSpace(session, sharedObjectId)
      return { type: 'enrolled', spaceId: sharedObjectId }
    }
    case JoinSpaceViaInviteResult.JoinSpaceViaInviteResult_PENDING_OWNER_APPROVAL:
      return { type: 'pending' }
    case JoinSpaceViaInviteResult.JoinSpaceViaInviteResult_OWNER_MUST_BE_ONLINE:
      return { type: 'owner_online_required' }
    case JoinSpaceViaInviteResult.JoinSpaceViaInviteResult_REJECTED:
      return { type: 'rejected' }
    default:
      throw new Error('Invite join returned an unknown result')
  }
}

/** JoinOutcome says what to do about how a join ended, over the ways on. */
function JoinOutcome({
  actions,
  children,
}: {
  actions: ReactNode
  children?: ReactNode
}) {
  return (
    <div className="space-y-6">
      {children && (
        <p
          role="status"
          className="text-foreground-alt text-sm leading-relaxed text-pretty break-words"
        >
          {children}
        </p>
      )}
      <div className="flex gap-2">{actions}</div>
    </div>
  )
}

/** OutcomeButton is one of an outcome's buttons, sharing its row evenly. */
function OutcomeButton(props: ComponentProps<typeof CardButton>) {
  return <CardButton size="page" className="min-w-0 flex-1" {...props} />
}

export interface JoinSpaceFormProps {
  state: JoinState
  isCloud: boolean
  hasSession: boolean
  // peerId is this Session's peer, which a dev server must list.
  peerId: string
  showServer: boolean
  backfill: boolean
  onBackfillChange: (backfill: boolean) => void
  onEdit: (action: JoinAction) => void
  onSubmit: () => void
  onOpen: (sharedObjectId: string) => void
  onClose: () => void
}

/**
 * JoinSpaceForm is the body of the join dialog: the invite field until the
 * join ends, then its outcome. Its states are in JoinSpaceDialog.tla.
 */
export function JoinSpaceForm(props: JoinSpaceFormProps) {
  const { state, onSubmit, onClose } = props
  const close = <OutcomeButton label="Close" onClick={onClose} />
  switch (state.phase) {
    case 'enrolled':
      return (
        <JoinOutcome
          actions={
            <OutcomeButton
              rank="primary"
              label="Open Space"
              onClick={() => state.spaceId && props.onOpen(state.spaceId)}
            />
          }
        />
      )
    case 'pending':
      return (
        <JoinOutcome
          actions={
            <>
              {close}
              <OutcomeButton
                rank="primary"
                label="Check again"
                onClick={onSubmit}
              />
            </>
          }
        >
          Ask the owner to approve you, then check again.
          {props.backfill &&
            ' If you close this first, choose Whole Space in its settings to keep a full copy.'}
        </JoinOutcome>
      )
    case 'owner_online_required':
      // The server address may be what is wrong, so its form stays open.
      if (props.showServer) return <JoinInviteForm {...props} />
      return (
        <JoinOutcome
          actions={
            <>
              {close}
              <OutcomeButton
                rank="primary"
                label="Try again"
                onClick={onSubmit}
              />
            </>
          }
        >
          Ask the owner to open the Space, then try again.
        </JoinOutcome>
      )
    case 'rejected':
      return (
        <JoinOutcome
          actions={
            <>
              {close}
              <OutcomeButton
                rank="primary"
                label="Use another"
                onClick={() => props.onEdit({ type: 'reset' })}
              />
            </>
          }
        >
          Ask the owner for a new one.
        </JoinOutcome>
      )
    default:
      return <JoinInviteForm {...props} />
  }
}

/**
 * JoinInviteForm takes the invite and submits it. With a server field, it also
 * shows that nobody answered.
 */
function JoinInviteForm({
  state,
  isCloud,
  hasSession,
  peerId,
  showServer,
  backfill,
  onBackfillChange,
  onEdit,
  onSubmit,
}: JoinSpaceFormProps) {
  const busy = state.phase === 'resolving' || state.phase === 'connecting'
  const unanswered = state.phase === 'owner_online_required'
  const label =
    unanswered || state.phase === 'error' ? 'Try again' : 'Join Space'
  return (
    <form
      className="space-y-4"
      onSubmit={(event) => {
        event.preventDefault()
        if (!busy) onSubmit()
      }}
    >
      <Field
        label={isCloud ? 'Invite code or link' : 'Invite link'}
        variant="mono"
        autoComplete="off"
        spellCheck={false}
        value={state.code}
        onChange={(e) => onEdit({ type: 'set_code', code: e.target.value })}
        disabled={busy}
        error={state.error}
      />

      {showServer && (
        <div className="space-y-2">
          <Field
            label="Server address"
            variant="mono"
            value={state.serverAddr}
            onChange={(e) =>
              onEdit({ type: 'set_server_addr', serverAddr: e.target.value })
            }
            placeholder="100.64.0.1:4101"
            disabled={busy}
            error={
              unanswered &&
              !!state.serverAddr.trim() &&
              'Check this address and that the server lists this Session.'
            }
            hint={
              unanswered &&
              'Ask the owner to open the Space, or enter their server.'
            }
          />
          {peerId && (
            <FactList>
              <FactRow label="This Session" value={peerId} />
            </FactList>
          )}
        </div>
      )}

      <label className="flex min-h-6 cursor-pointer items-start gap-2.5 text-xs select-none">
        <input
          type="checkbox"
          className="accent-brand mt-0.5 size-4 shrink-0 cursor-pointer"
          checked={backfill}
          disabled={busy}
          onChange={(e) => onBackfillChange(e.target.checked)}
        />
        <span>
          <span className="text-foreground block text-sm">
            Keep a full copy on this device
          </span>
          <span className="text-foreground-alt/70 mt-0.5 block">
            Otherwise items download when you open them.
          </span>
        </span>
      </label>

      <CardButton
        type="submit"
        size="page"
        rank="primary"
        icon={busy && <Spinner />}
        label={busy ? 'Joining…' : label}
        disabled={busy || !hasSession || !state.code.trim()}
        className="w-full"
      />
    </form>
  )
}

// JoinSpaceDialog allows a user to join a shared space via invite code or link.
export function JoinSpaceDialog({
  open,
  onOpenChange,
  onAccepted,
  initialCode,
}: JoinSpaceDialogProps) {
  const submitGenerationRef = useRef(0)
  const session = useResourceValue(SessionContext.useContext())
  const { isCloud, peerId } = useSessionInfo(session)
  const showServer = !!import.meta.env?.DEV && !isCloud
  const [state, dispatch] = useReducer(joinReducer, {
    ...initialJoinState,
    code: initialCode ?? '',
  })
  const [backfill, setBackfill] = useState(false)

  useEffect(() => {
    if (!open) {
      submitGenerationRef.current += 1
      dispatch({ type: 'reset' })
    }
    return () => {
      submitGenerationRef.current += 1
    }
  }, [open])

  const handleOpenChange = useCallback(
    (next: boolean) => {
      if (!next) {
        submitGenerationRef.current += 1
        dispatch({ type: 'reset' })
      }
      onOpenChange(next)
    },
    [onOpenChange],
  )

  const handleSubmit = useCallback(async () => {
    if (!session || !state.code.trim()) return
    const input = state.code.trim()
    const generation = ++submitGenerationRef.current

    dispatch({ type: 'resolving' })
    try {
      const inviteMsg = await resolveInvite(session, input, isCloud)
      if (generation !== submitGenerationRef.current) return
      dispatch({ type: 'connecting' })
      const resp = await session.joinSpaceViaInvite(
        inviteMsg,
        undefined,
        showServer ? state.serverAddr.trim() : '',
      )
      if (generation !== submitGenerationRef.current) return
      dispatch(joinResultAction(session, resp, backfill))
    } catch (err) {
      if (generation !== submitGenerationRef.current) return
      dispatch({
        type: 'error',
        message: err instanceof Error ? err.message : 'Failed to join space',
      })
    }
  }, [session, state.code, state.serverAddr, showServer, isCloud, backfill])

  return (
    <Dialog open={open} onOpenChange={handleOpenChange}>
      <DialogContent className="max-w-md" aria-describedby={undefined}>
        <DialogHeader className="mr-6 text-left" aria-live="polite">
          <DialogTitle variant="wrapping">{joinTitle(state)}</DialogTitle>
        </DialogHeader>
        <JoinSpaceForm
          state={state}
          isCloud={isCloud}
          hasSession={!!session}
          peerId={peerId}
          showServer={showServer}
          backfill={backfill}
          onBackfillChange={setBackfill}
          onEdit={dispatch}
          onSubmit={() => void handleSubmit()}
          onOpen={onAccepted}
          onClose={() => handleOpenChange(false)}
        />
      </DialogContent>
    </Dialog>
  )
}

// backfillJoinedSpace makes this device download the whole joined Space. The
// join already succeeded, so a failure only reports where to choose again.
async function backfillJoinedSpace(
  session: Session,
  sharedObjectId: string,
): Promise<void> {
  const resources: Array<{ [Symbol.dispose](): void }> = []
  const cleanup = <T extends { [Symbol.dispose](): void } | null | undefined>(
    resource: T,
  ): T => {
    if (resource) resources.push(resource)
    return resource
  }
  try {
    const space = await mountSpace({
      session,
      spaceResp: {
        sharedObjectRef: { providerResourceRef: { id: sharedObjectId } },
      },
      abortSignal: new AbortController().signal,
      cleanup,
    })
    await space.setSpaceBackfill(true)
  } catch (err) {
    toast.error('Could not download the whole Space', {
      description: `${err instanceof Error ? err.message : String(err)}. Choose Whole Space in the Space settings to try again.`,
    })
  } finally {
    for (const resource of resources.reverse()) resource[Symbol.dispose]()
  }
}

// resolveInvite resolves the user's input to an SOInviteMessage.
// Full links and pending bearer handoffs decode locally. Unmarked inputs are
// cloud short codes.
async function resolveInvite(
  session: Session,
  input: string,
  isCloud: boolean,
): Promise<SOInviteMessage> {
  if (input.startsWith('http') || input.startsWith(BEARER_INVITE_PREFIX)) {
    // A cut-off or mistyped link fails in URL parsing or the decoder, whose
    // own words name bytes and field numbers.
    try {
      let encoded: string
      if (input.startsWith('http')) {
        const url = new URL(input)
        const path = url.hash ? url.hash.slice(1) : url.pathname
        const segments = path.split('/')
        encoded = segments[segments.length - 1] ?? ''
      } else {
        encoded = input.slice(BEARER_INVITE_PREFIX.length)
      }
      if (!encoded) throw new Error('empty invite')
      return SOInviteMessage.fromBinary(base58Decode(encoded))
    } catch {
      throw new Error(
        'This invite link is incomplete or damaged. Copy the whole link, or ask for a new one.',
      )
    }
  }

  if (!isCloud) {
    throw new Error(
      'Paste an invite link (short codes require a cloud account)',
    )
  }
  const resp = await session.spacewave.lookupInviteCode(input)
  if (!resp.inviteMessage) {
    throw new Error('Invite code not found')
  }
  return resp.inviteMessage
}
