/* eslint-disable react-doctor/async-await-in-loop */
import { useCallback, useMemo, useReducer, useRef, type ReactNode } from 'react'
import { LuCheck, LuMonitor, LuTrash2, LuX } from 'react-icons/lu'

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
import { DashboardButton } from '@s4wave/web/ui/DashboardButton.js'
import { truncatePeerId } from '@s4wave/web/ui/credential/auth-utils.js'
import { LoadingInline } from '@s4wave/web/ui/loading/LoadingInline.js'
import { MiddleEllipsis } from '@s4wave/web/ui/MiddleEllipsis.js'
import {
  SettingsBlock,
  SettingsCard,
  SettingsSection,
} from '@s4wave/web/ui/SettingsSection.js'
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
  // initial is the letter the row's avatar shows. A member known only by an
  // identifier has none, and its avatar shows a device.
  initial?: string
  // unverified marks a member whose account claim is disputed.
  unverified?: boolean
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
      unverified: true,
    }
  }
  if (member.entityId) {
    return {
      name: member.entityId,
      detail: devices,
      initial: [...member.entityId][0],
    }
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

// InvitesSection lists the active invites with their revoke actions.
function InvitesSection({
  invites,
  canRevoke,
  revokingInvite,
  onRevoke,
}: {
  invites: SOInvite[]
  canRevoke: boolean
  revokingInvite: string | undefined
  onRevoke: (inviteId: string) => void
}) {
  return (
    <SettingsSection title="Invites">
      <SettingsCard>
        {invites.map((inv) => (
          <InviteRow
            key={inv.inviteId}
            invite={inv}
            canRevoke={canRevoke}
            revoking={revokingInvite === inv.inviteId}
            onRevoke={() => onRevoke(inv.inviteId ?? '')}
          />
        ))}
      </SettingsCard>
    </SettingsSection>
  )
}

// PendingRequestsSection lists the people who ask to join, each with an accept
// and a reject action.
function PendingRequestsSection({
  entries,
  processingEntry,
  onProcess,
}: {
  entries: MailboxEntryInfo[]
  processingEntry: bigint | undefined
  onProcess: (entryId: bigint, accept: boolean) => void
}) {
  return (
    <SettingsSection title="Requests to join">
      <SettingsCard>
        {entries.map((entry) => (
          <PendingRequestRow
            key={String(entry.id)}
            entry={entry}
            processing={processingEntry === entry.id}
            onAccept={() => onProcess(entry.id ?? BigInt(0), true)}
            onReject={() => onProcess(entry.id ?? BigInt(0), false)}
          />
        ))}
      </SettingsCard>
    </SettingsSection>
  )
}

// SpaceMembersPanelProps configures the members panel.
export interface SpaceMembersPanelProps {
  // action sits beside the Members heading, such as the way to invite people.
  action?: ReactNode
}

// SpaceMembersPanel is the Members lens of the Space Inspector: the people who
// ask to join, the members and the active invites.
export function SpaceMembersPanel({ action }: SpaceMembersPanelProps) {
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
      action={action}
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
  action?: ReactNode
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
  action,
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

  return (
    <div className="space-y-6">
      {mailboxEntries.length > 0 && (
        <PendingRequestsSection
          entries={mailboxEntries}
          processingEntry={state.processingEntry}
          onProcess={onProcess}
        />
      )}

      <SettingsSection title="Members" action={action}>
        <SettingsCard>
          {!spaceSharingState && (
            <SettingsBlock>
              <LoadingInline label="Loading members" tone="muted" size="sm" />
            </SettingsBlock>
          )}
          {spaceSharingState && participantInfo.length === 0 && (
            <SettingsBlock>
              <p className="text-foreground-alt/60 text-xs">No members yet</p>
            </SettingsBlock>
          )}
          {participantInfo.length > 0 && (
            <ul
              className="divide-foreground/6 divide-y"
              data-testid="space-members-panel"
            >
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
        </SettingsCard>
        {state.error && (
          <p role="alert" className="text-destructive mt-2 text-xs">
            {state.error}
          </p>
        )}
      </SettingsSection>

      {invites.length > 0 && (
        <InvitesSection
          invites={invites}
          canRevoke={canManage}
          revokingInvite={state.revokingInvite}
          onRevoke={onRevoke}
        />
      )}
    </div>
  )
}

// memberGrid is the column template every member row shares: the name,
// a role column, and an action column kept on rows without an action so
// the roles line up down the list.
const memberGrid = 'grid grid-cols-member-row items-center gap-x-2'

// iconButton is the 24px press at the end of a row. A coarse pointer gets a
// 44px target around it that takes no room in the row.
const iconButton =
  'focus-ring relative before:absolute before:-inset-2.5 fine-pointer:before:hidden text-foreground-alt/60 flex size-6 shrink-0 cursor-pointer items-center justify-center rounded transition-colors disabled:cursor-default disabled:opacity-50'

// MemberAvatar is the 28px mark that leads a person's row: the first letter of
// the username, or a device for a member known only by an identifier. The
// viewer's own mark is tinted.
function MemberAvatar({
  initial,
  isSelf,
}: {
  initial?: string
  isSelf?: boolean
}) {
  return (
    <span
      aria-hidden
      className={cn(
        'flex size-7 shrink-0 items-center justify-center rounded-full text-xs font-medium uppercase select-none',
        isSelf
          ? 'bg-brand/10 text-brand'
          : 'bg-foreground/5 text-foreground-alt',
      )}
    >
      {initial ?? <LuMonitor className="size-3.5" />}
    </span>
  )
}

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
  const removeRef = useRef<HTMLButtonElement>(null)

  // Cancel removes the button that had focus, so focus returns to the press
  // that asked.
  const cancel = () => {
    props.onCancelRemove()
    removeRef.current?.focus()
  }

  return (
    <li
      className="px-3.5 py-2.5"
      data-testid="space-member-row"
      data-member-id={props.memberId}
    >
      <div className="flex items-center gap-3">
        <MemberAvatar initial={label.initial} isSelf={props.isSelf} />
        <div className={cn(memberGrid, 'min-w-0 flex-1')}>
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
              className={cn(
                'mt-0.5 truncate text-xs',
                label.unverified ? 'text-warning' : 'text-foreground-alt/60',
              )}
              data-testid="space-member-detail"
            >
              {label.detail}
            </div>
          </div>
          <span className="text-foreground-alt text-xs">
            {roleName(props.role)}
          </span>
          {props.canRemove &&
            (props.removing ? (
              <span className="flex size-6 items-center justify-center">
                <Spinner size="sm" />
              </span>
            ) : (
              <button
                ref={removeRef}
                type="button"
                aria-label={`Remove ${label.name}`}
                aria-expanded={props.confirming}
                onClick={
                  props.confirming ? props.onCancelRemove : props.onAskRemove
                }
                className={cn(iconButton, 'hover:text-destructive')}
                data-testid="space-member-remove"
              >
                <LuX aria-hidden className="size-3.5" />
              </button>
            ))}
        </div>
      </div>
      {props.confirming && (
        <div
          className="mt-2 flex flex-wrap items-center justify-end gap-2"
          data-testid="space-member-confirm"
        >
          <span className="text-foreground min-w-0 flex-1 basis-48 text-xs">
            {props.groupControl
              ? 'Ask the group to remove this member?'
              : 'Remove this member from the Space?'}
          </span>
          <DashboardButton icon={null} onClick={cancel}>
            Cancel
          </DashboardButton>
          <DashboardButton
            icon={null}
            variant="destructive"
            onClick={props.onRemove}
            data-testid="space-member-confirm-remove"
          >
            {props.groupControl ? 'Ask group' : 'Remove'}
          </DashboardButton>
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
  const role = roleName(inv.role ?? SOParticipantRole.SOParticipantRole_UNKNOWN)
  const uses = inv.uses ?? 0
  const usageText = inv.maxUses
    ? `Used ${uses} of ${inv.maxUses}`
    : `Used ${uses}`

  return (
    <div className="flex items-center gap-2 px-3.5 py-2.5">
      <div className="min-w-0 flex-1">
        <div className="text-foreground truncate text-xs font-medium">
          {role} invite
        </div>
        <div className="text-foreground-alt/60 mt-0.5 flex min-w-0 gap-2 text-xs">
          <span className="shrink-0 tabular-nums">{usageText}</span>
          <span className="truncate font-mono">
            {truncatePeerId(inv.inviteId ?? '')}
          </span>
        </div>
      </div>
      {props.canRevoke && (
        <button
          type="button"
          aria-label="Revoke invite"
          onClick={props.onRevoke}
          disabled={props.revoking}
          className={cn(iconButton, 'hover:text-destructive')}
        >
          {props.revoking ? (
            <Spinner size="sm" />
          ) : (
            <LuTrash2 aria-hidden className="size-3.5" />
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
    <div className="flex flex-wrap items-center justify-end gap-2 px-3.5 py-2.5">
      <div className="flex min-w-0 flex-1 basis-48 items-center gap-3">
        <MemberAvatar initial={[...(props.entry.entityId ?? '')][0]} />
        <div className="min-w-0 flex-1">
          <div
            className="text-foreground truncate text-xs font-medium"
            data-testid="pending-request-label"
          >
            {primaryLabel}
          </div>
          <div className="text-foreground-alt/60 mt-0.5 flex min-w-0 gap-2 text-xs empty:hidden">
            {secondaryLabel && (
              <span className="truncate font-mono">{secondaryLabel}</span>
            )}
            {inviteLabel && <span className="shrink-0">{inviteLabel}</span>}
          </div>
        </div>
      </div>
      {props.processing ? (
        <span className="flex h-7 items-center">
          <Spinner size="sm" variant="subtle" />
        </span>
      ) : (
        <>
          <DashboardButton
            icon={<LuX aria-hidden className="size-3.5" />}
            aria-label="Reject join request"
            onClick={props.onReject}
          >
            Reject
          </DashboardButton>
          <DashboardButton
            icon={<LuCheck aria-hidden className="size-3.5" />}
            variant="primary"
            aria-label="Accept join request"
            onClick={props.onAccept}
          >
            Accept
          </DashboardButton>
        </>
      )}
    </div>
  )
}
