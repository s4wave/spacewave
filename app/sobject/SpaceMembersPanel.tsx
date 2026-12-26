/* eslint-disable react-doctor/async-await-in-loop */
import { useCallback, useMemo, useReducer } from 'react'
import { LuCheck, LuTrash2, LuUsers, LuX } from 'react-icons/lu'

import { SOParticipantRole } from '@s4wave/core/sobject/sobject.pb.js'
import type { SOInvite } from '@s4wave/core/sobject/sobject.pb.js'
import type { MailboxEntryInfo } from '@s4wave/sdk/provider/spacewave/spacewave.pb.js'
import {
  SpaceControl,
  type SpaceParticipantInfo,
  type SpaceSharingState,
} from '@s4wave/sdk/space/space.pb.js'
import { useResourceValue } from '@aptre/bldr-sdk/hooks/useResource.js'
import { SessionContext } from '@s4wave/web/contexts/resource-contexts.js'
import { SpaceContainerContext } from '@s4wave/web/contexts/space-container-context.js'
import { cn } from '@s4wave/web/style/utils.js'
import { truncatePeerId } from '@s4wave/web/ui/credential/auth-utils.js'
import { InfoCard } from '@s4wave/web/ui/InfoCard.js'
import { LoadingInline } from '@s4wave/web/ui/loading/LoadingInline.js'
import { MiddleEllipsis } from '@s4wave/web/ui/MiddleEllipsis.js'
import { Spinner } from '@s4wave/web/ui/loading/Spinner.js'
import { toast } from '@s4wave/web/ui/toast.js'
import type { Session } from '@s4wave/sdk/session/session.js'

const roleLabels: Record<number, string> = {
  [SOParticipantRole.SOParticipantRole_OWNER]: 'Owner',
  [SOParticipantRole.SOParticipantRole_WRITER]: 'Writer',
  [SOParticipantRole.SOParticipantRole_READER]: 'Reader',
}

function roleName(role: SOParticipantRole): string {
  return roleLabels[role] ?? 'Unknown'
}

// PanelState follows SpaceMembersPanel.tla: confirmingMember is the row
// showing its confirm line, removingMember the row whose removal is in
// flight.
export interface PanelState {
  confirmingMember: string | undefined
  removingMember: string | undefined
  revokingInvite: string | undefined
  processingEntry: bigint | undefined
  error: string | undefined
}

type PanelAction =
  | { type: 'confirm'; memberId: string }
  | { type: 'cancel' }
  | { type: 'removing'; memberId: string }
  | { type: 'revoking'; inviteId: string }
  | { type: 'processing'; entryId: bigint }
  | { type: 'done' }
  | { type: 'error'; message: string }

function reducer(state: PanelState, action: PanelAction): PanelState {
  switch (action.type) {
    case 'confirm':
      return { ...state, confirmingMember: action.memberId, error: undefined }
    case 'cancel':
      return { ...state, confirmingMember: undefined }
    case 'removing':
      return {
        ...state,
        confirmingMember: undefined,
        removingMember: action.memberId,
        error: undefined,
      }
    case 'revoking':
      return { ...state, revokingInvite: action.inviteId, error: undefined }
    case 'processing':
      return { ...state, processingEntry: action.entryId, error: undefined }
    case 'done':
      return {
        confirmingMember: undefined,
        removingMember: undefined,
        revokingInvite: undefined,
        processingEntry: undefined,
        error: undefined,
      }
    case 'error':
      return {
        ...state,
        removingMember: undefined,
        revokingInvite: undefined,
        processingEntry: undefined,
        error: action.message,
      }
  }
}

function getParticipantKey(member: SpaceParticipantInfo): string {
  if (member.accountId) return member.accountId
  if (member.peerIds && member.peerIds.length !== 0) return member.peerIds[0]
  return 'unknown'
}

// MemberLabel is how a member row names its member: a short name for
// prose and button names, the whole identifier when the member has no
// username (drawn shortened in its middle to fit), and a detail line saying
// what kind of member it is and how many devices it has.
interface MemberLabel {
  name: string
  id?: string
  detail: string
  // includesSelf is true when name already indicates the current viewer.
  includesSelf?: boolean
}

function deviceCountText(count: number): string {
  return count === 1 ? '1 device' : `${count} devices`
}

// getMemberLabel names a member by its attested username, else its account,
// else its first peer. A disputed account names no single member, so its
// row is named by its peer and the account is shown only as a claim.
function getMemberLabel(member: SpaceParticipantInfo): MemberLabel {
  const peerIds = member.peerIds ?? []
  const devices = deviceCountText(peerIds.length)
  if (member.accountDisputed && member.accountId) {
    return {
      name: truncatePeerId(peerIds[0] ?? ''),
      id: peerIds[0],
      detail: `Unverified claim to account ${truncatePeerId(member.accountId)}`,
    }
  }
  if (member.entityId) {
    return { name: member.entityId, detail: devices }
  }
  if (member.accountId) {
    return {
      name: truncatePeerId(member.accountId),
      id: member.accountId,
      detail: `Unnamed account, ${devices}`,
    }
  }
  if (member.isSelf) {
    return {
      name: 'This device (You)',
      detail: peerIds[0] ? truncatePeerId(peerIds[0]) : 'Local device',
      includesSelf: true,
    }
  }
  return {
    name: truncatePeerId(peerIds[0] ?? ''),
    id: peerIds[0],
    detail: 'Device without an account',
  }
}

// sortMembers lists the viewer first, then members by role, strongest
// first, keeping the sharing state's name order within a role.
function sortMembers(members: SpaceParticipantInfo[]): SpaceParticipantInfo[] {
  return members.toSorted((a, b) => {
    if (!!a.isSelf !== !!b.isSelf) return a.isSelf ? -1 : 1
    return (b.role ?? 0) - (a.role ?? 0)
  })
}

function getMailboxEntryPrimaryLabel(entry: MailboxEntryInfo): string {
  return entry.entityId || entry.accountId || truncatePeerId(entry.peerId ?? '')
}

function getMailboxEntrySecondaryLabel(entry: MailboxEntryInfo): string {
  if (entry.entityId && entry.accountId) return entry.accountId
  if (entry.accountId && entry.peerId) return truncatePeerId(entry.peerId)
  if (entry.peerId) return truncatePeerId(entry.peerId)
  return ''
}

function getMailboxEntryInviteLabel(entry: MailboxEntryInfo): string {
  if (!entry.inviteId) return ''
  return `via ${truncatePeerId(entry.inviteId)}`
}

/**
 * useSpaceMemberActions runs the remove, revoke, and process-request actions
 * of the members panel and tracks which row is busy.
 */
function useSpaceMemberActions(
  session: Session | null | undefined,
  spaceId: string | undefined,
) {
  const [state, dispatch] = useReducer(reducer, {
    confirmingMember: undefined,
    removingMember: undefined,
    revokingInvite: undefined,
    processingEntry: undefined,
    error: undefined,
  })

  const handleRemove = useCallback(
    async (member: SpaceParticipantInfo) => {
      if (!session || !spaceId) return
      dispatch({ type: 'removing', memberId: getParticipantKey(member) })
      try {
        let awaitingGroup = false
        // A disputed account resolves to whoever owns it, not to the
        // peers this row shows, so remove those peers instead.
        if (session.spacewave && member.accountId && !member.accountDisputed) {
          const resp = await session.spacewave.removeSpaceMember(
            spaceId,
            member.accountId,
          )
          awaitingGroup = !!resp.awaitingGroup
        } else if (member.peerIds?.length) {
          const resp = await session.removeSpaceParticipants(
            spaceId,
            member.peerIds,
          )
          awaitingGroup = !!resp.awaitingGroup
        }
        dispatch({ type: 'done' })
        if (awaitingGroup) {
          toast.info('Asked the group', {
            description: `${getMemberLabel(member).name} leaves once enough members agree.`,
          })
        }
      } catch (err) {
        dispatch({
          type: 'error',
          message:
            err instanceof Error ? err.message : 'Failed to remove member',
        })
      }
    },
    [session, spaceId],
  )

  const handleRevoke = useCallback(
    async (inviteId: string) => {
      if (!session || !spaceId) return
      dispatch({ type: 'revoking', inviteId })
      try {
        await session.revokeSpaceInvite(spaceId, inviteId)
        dispatch({ type: 'done' })
      } catch (err) {
        dispatch({
          type: 'error',
          message:
            err instanceof Error ? err.message : 'Failed to revoke invite',
        })
      }
    },
    [session, spaceId],
  )

  const handleProcessEntry = useCallback(
    async (entryId: bigint, accept: boolean) => {
      if (!session || !spaceId) return
      dispatch({ type: 'processing', entryId })
      try {
        await session.spacewave.processMailboxEntry(spaceId, entryId, accept)
        dispatch({ type: 'done' })
      } catch (err) {
        dispatch({
          type: 'error',
          message:
            err instanceof Error ? err.message : 'Failed to process request',
        })
      }
    },
    [session, spaceId],
  )

  const confirmRemove = useCallback(
    (memberId: string) => dispatch({ type: 'confirm', memberId }),
    [],
  )
  const cancelRemove = useCallback(() => dispatch({ type: 'cancel' }), [])

  return {
    state,
    confirmRemove,
    cancelRemove,
    handleRemove,
    handleRevoke,
    handleProcessEntry,
  }
}

/** InvitesSection lists the active invites with their revoke actions. */
function InvitesSection({
  invites,
  bordered,
  canRevoke,
  revokingInvite,
  onRevoke,
}: {
  invites: SOInvite[]
  bordered: boolean
  canRevoke: boolean
  revokingInvite: string | undefined
  onRevoke: (inviteId: string) => void
}) {
  return (
    <div className={cn(bordered && 'border-foreground/6 mt-2 border-t pt-2')}>
      <div className="text-foreground-alt/60 micro-text mb-1 font-medium tracking-wider uppercase">
        Invites
      </div>
      <div className="space-y-1">
        {invites.map((inv) => (
          <InviteRow
            key={inv.inviteId}
            invite={inv}
            canRevoke={canRevoke}
            revoking={revokingInvite === inv.inviteId}
            onRevoke={() => onRevoke(inv.inviteId ?? '')}
          />
        ))}
      </div>
    </div>
  )
}

/**
 * PendingRequestsSection lists the pending mailbox requests with accept and
 * reject actions.
 */
function PendingRequestsSection({
  entries,
  bordered,
  processingEntry,
  onProcess,
}: {
  entries: MailboxEntryInfo[]
  bordered: boolean
  processingEntry: bigint | undefined
  onProcess: (entryId: bigint, accept: boolean) => void
}) {
  return (
    <div className={cn(bordered && 'border-foreground/6 mt-2 border-t pt-2')}>
      <div className="text-foreground-alt/60 micro-text mb-1 font-medium tracking-wider uppercase">
        Pending Requests
      </div>
      {entries.length > 0 ? (
        <div className="space-y-1">
          {entries.map((entry) => (
            <PendingRequestRow
              key={String(entry.id)}
              entry={entry}
              processing={processingEntry === entry.id}
              onAccept={() => onProcess(entry.id ?? BigInt(0), true)}
              onReject={() => onProcess(entry.id ?? BigInt(0), false)}
            />
          ))}
        </div>
      ) : (
        <div
          className="text-foreground-alt/60 px-1 py-0.5 text-xs"
          data-testid="pending-request-empty"
        >
          No pending requests yet
        </div>
      )}
    </div>
  )
}

// SpaceMembersPanelProps configures the members panel.
export interface SpaceMembersPanelProps {
  // compact tightens the surrounding card padding for a narrow container.
  compact?: boolean
}

// SpaceMembersPanel displays active members and invites for a space.
export function SpaceMembersPanel({ compact = false }: SpaceMembersPanelProps) {
  const session = useResourceValue(SessionContext.useContext())
  const { spaceId, spaceSharingState } = SpaceContainerContext.useContext()

  const {
    state,
    confirmRemove,
    cancelRemove,
    handleRemove,
    handleRevoke,
    handleProcessEntry,
  } = useSpaceMemberActions(session, spaceId)

  return (
    <SpaceMembersPanelView
      compact={compact}
      sharingState={spaceSharingState ?? undefined}
      state={state}
      onAskRemove={confirmRemove}
      onCancelRemove={cancelRemove}
      onRemove={(member) => void handleRemove(member)}
      onRevoke={(inviteId) => void handleRevoke(inviteId)}
      onProcess={(entryId, accept) => void handleProcessEntry(entryId, accept)}
    />
  )
}

// SpaceMembersPanelViewProps are the sharing state, the panel's action
// state, and the actions SpaceMembersPanelView renders.
export interface SpaceMembersPanelViewProps {
  compact?: boolean
  // sharingState is undefined while it loads.
  sharingState: SpaceSharingState | undefined
  state: PanelState
  onAskRemove: (memberId: string) => void
  onCancelRemove: () => void
  onRemove: (member: SpaceParticipantInfo) => void
  onRevoke: (inviteId: string) => void
  onProcess: (entryId: bigint, accept: boolean) => void
}

// SpaceMembersPanelView renders the members panel for one sharing state and
// action state, so fixtures can draw each state SpaceMembersPanel.tla
// reaches.
export function SpaceMembersPanelView({
  compact = false,
  sharingState: spaceSharingState,
  state,
  onAskRemove,
  onCancelRemove,
  onRemove,
  onRevoke,
  onProcess,
}: SpaceMembersPanelViewProps) {
  const participantInfo = useMemo(
    () => sortMembers(spaceSharingState?.participantInfo ?? []),
    [spaceSharingState?.participantInfo],
  )
  const invites = useMemo(
    () => (spaceSharingState?.invites ?? []).filter((inv) => !inv.revoked),
    [spaceSharingState?.invites],
  )
  const mailboxEntries = useMemo(
    () =>
      (spaceSharingState?.mailboxEntries ?? []).filter(
        (entry) => entry.status === 'pending',
      ),
    [spaceSharingState?.mailboxEntries],
  )
  const canManage = spaceSharingState?.canManage ?? false
  // Under group control a voter asks the group to remove a member.
  const groupControl =
    spaceSharingState?.control === SpaceControl.SpaceControl_GROUP
  const canRemove = groupControl ? !!spaceSharingState?.canVote : canManage

  const empty =
    !!spaceSharingState &&
    participantInfo.length === 0 &&
    invites.length === 0 &&
    mailboxEntries.length === 0
  const showPendingRequests = mailboxEntries.length > 0 || invites.length > 0

  return (
    <InfoCard compact={compact}>
      {!spaceSharingState && (
        <div className="p-1">
          <LoadingInline label="Loading sharing state" tone="muted" size="sm" />
        </div>
      )}

      {empty && (
        <div className="text-foreground-alt/60 flex items-center gap-2 p-1 text-xs">
          <LuUsers className="size-3.5 shrink-0" />
          <span>No users added yet</span>
        </div>
      )}

      {participantInfo.length > 0 && (
        <ul className="space-y-1" data-testid="space-members-panel">
          {participantInfo.map((member) => {
            const memberId = getParticipantKey(member)
            return (
              <MemberRow
                key={memberId}
                memberId={memberId}
                label={getMemberLabel(member)}
                role={
                  member.role ?? SOParticipantRole.SOParticipantRole_UNKNOWN
                }
                isSelf={member.isSelf ?? false}
                groupControl={groupControl}
                canRemove={canRemove && !member.isSelf}
                confirming={state.confirmingMember === memberId}
                removing={state.removingMember === memberId}
                onAskRemove={() => onAskRemove(memberId)}
                onCancelRemove={onCancelRemove}
                onRemove={() => onRemove(member)}
              />
            )
          })}
        </ul>
      )}

      {invites.length > 0 && (
        <InvitesSection
          invites={invites}
          bordered={participantInfo.length > 0}
          canRevoke={canManage}
          revokingInvite={state.revokingInvite}
          onRevoke={onRevoke}
        />
      )}

      {showPendingRequests && (
        <PendingRequestsSection
          entries={mailboxEntries}
          bordered={participantInfo.length > 0 || invites.length > 0}
          processingEntry={state.processingEntry}
          onProcess={onProcess}
        />
      )}

      {state.error && (
        <p className="text-destructive mt-1 text-xs">{state.error}</p>
      )}
    </InfoCard>
  )
}

// memberGrid is the column template every member row shares: the name,
// a role column, and an action column kept on rows without an action so
// the roles line up down the list.
const memberGrid = 'grid grid-cols-member-row gap-x-2'

const rowButton =
  'focus-visible:ring-brand/60 rounded outline-none focus-visible:ring-1 disabled:opacity-50'

function MemberRow(props: {
  memberId: string
  label: MemberLabel
  role: SOParticipantRole
  isSelf: boolean
  groupControl: boolean
  canRemove: boolean
  confirming: boolean
  removing: boolean
  onAskRemove: () => void
  onCancelRemove: () => void
  onRemove: () => void
}) {
  const { label } = props
  return (
    <li
      className={cn(memberGrid, 'items-start py-0.5')}
      data-testid="space-member-row"
      data-member-id={props.memberId}
    >
      <div className="min-w-0">
        <div
          className="text-foreground flex min-w-0 text-xs"
          data-testid="space-member-label"
        >
          {label.id ? (
            <MiddleEllipsis value={label.id} className="flex-initial" />
          ) : (
            <span className="truncate font-medium">{label.name}</span>
          )}
          {props.isSelf && !label.includesSelf && (
            <span className="text-foreground-alt/60 shrink-0 whitespace-pre">
              {' '}
              (you)
            </span>
          )}
        </div>
        <div
          className="text-foreground-alt/60 truncate text-xs"
          data-testid="space-member-detail"
        >
          {label.detail}
        </div>
      </div>
      <span className="text-foreground-alt/60 text-xs">
        {roleName(props.role)}
      </span>
      {/* The 24px target centers on the 16px name line. */}
      <span className="-my-1 flex justify-center">
        {props.canRemove &&
          (props.removing ? (
            <Spinner size="sm" />
          ) : (
            <button
              type="button"
              aria-label={`Remove ${label.name}`}
              aria-expanded={props.confirming}
              onClick={
                props.confirming ? props.onCancelRemove : props.onAskRemove
              }
              className={cn(
                rowButton,
                'text-foreground-alt/40 hover:text-destructive flex size-6 cursor-pointer items-center justify-center transition-colors',
              )}
              data-testid="space-member-remove"
            >
              <LuX aria-hidden className="size-3" />
            </button>
          ))}
      </span>
      {props.confirming && (
        <div
          className="border-foreground/6 col-span-3 mt-1 flex items-center gap-2 border-t pt-1.5"
          data-testid="space-member-confirm"
        >
          <span className="text-foreground-alt/70 min-w-0 flex-1 text-xs">
            {props.groupControl
              ? 'Ask the group to remove this member?'
              : 'Remove this member from the Space?'}
          </span>
          <button
            type="button"
            onClick={props.onCancelRemove}
            className={cn(
              rowButton,
              'text-foreground-alt/70 hover:text-foreground h-6 cursor-pointer px-2 text-xs transition-colors',
            )}
          >
            Cancel
          </button>
          <button
            type="button"
            onClick={props.onRemove}
            className={cn(
              rowButton,
              'bg-destructive/15 text-destructive hover:bg-destructive/25 h-6 cursor-pointer px-2 text-xs transition-colors',
            )}
            data-testid="space-member-confirm-remove"
          >
            {props.groupControl ? 'Ask group' : 'Remove'}
          </button>
        </div>
      )}
    </li>
  )
}

function InviteRow(props: {
  invite: SOInvite
  canRevoke: boolean
  revoking: boolean
  onRevoke: () => void
}) {
  const inv = props.invite
  const usageText = inv.maxUses
    ? `${inv.uses ?? 0}/${inv.maxUses} uses`
    : `${inv.uses ?? 0} uses`

  return (
    <div className="flex items-center gap-2 py-0.5">
      <span className="text-foreground-alt/60 min-w-0 flex-1 truncate font-mono text-xs">
        {truncatePeerId(inv.inviteId ?? '')}
      </span>
      <span className="text-foreground-alt/60 text-xs">
        {roleName(inv.role ?? SOParticipantRole.SOParticipantRole_UNKNOWN)}
      </span>
      <span className="text-foreground-alt/60 text-xs">{usageText}</span>
      {props.canRevoke && (
        <button
          type="button"
          aria-label="Revoke invite"
          onClick={props.onRevoke}
          disabled={props.revoking}
          className="text-foreground-alt/60 hover:text-destructive cursor-pointer transition-colors disabled:opacity-50"
        >
          {props.revoking ? (
            <Spinner size="sm" />
          ) : (
            <LuTrash2 className="size-3" />
          )}
        </button>
      )}
    </div>
  )
}

function PendingRequestRow(props: {
  entry: MailboxEntryInfo
  processing: boolean
  onAccept: () => void
  onReject: () => void
}) {
  const primaryLabel = getMailboxEntryPrimaryLabel(props.entry)
  const secondaryLabel = getMailboxEntrySecondaryLabel(props.entry)
  const inviteLabel = getMailboxEntryInviteLabel(props.entry)

  return (
    <div className="flex items-center gap-2 py-0.5">
      <div className="min-w-0 flex-1">
        <div
          className="text-foreground truncate text-xs font-medium"
          data-testid="pending-request-label"
        >
          {primaryLabel}
        </div>
        {secondaryLabel && (
          <div className="text-foreground-alt/60 truncate font-mono text-xs">
            {secondaryLabel}
          </div>
        )}
      </div>
      {inviteLabel && (
        <span className="text-foreground-alt/60 text-xs">{inviteLabel}</span>
      )}
      {props.processing ? (
        <Spinner size="sm" variant="subtle" />
      ) : (
        <>
          <button
            type="button"
            aria-label="Accept join request"
            onClick={props.onAccept}
            className="text-foreground-alt/60 cursor-pointer transition-colors hover:text-green-500"
          >
            <LuCheck aria-hidden className="size-3" />
          </button>
          <button
            type="button"
            aria-label="Reject join request"
            onClick={props.onReject}
            className="text-foreground-alt/60 hover:text-destructive cursor-pointer transition-colors"
          >
            <LuX aria-hidden className="size-3" />
          </button>
        </>
      )}
    </div>
  )
}
