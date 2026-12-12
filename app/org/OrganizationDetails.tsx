import { useCallback, useId, useState } from 'react'
import {
  LuBuilding2,
  LuCircleAlert,
  LuCreditCard,
  LuLink,
  LuLogOut,
  LuPencil,
  LuRefreshCw,
  LuSave,
  LuSettings,
  LuShieldAlert,
  LuTriangleAlert,
  LuUserPlus,
  LuUsers,
  LuX,
} from 'react-icons/lu'

import { Spinner } from '@s4wave/web/ui/loading/Spinner.js'

import {
  SharedObjectHealthCommonReason,
  SharedObjectHealthStatus,
  type SharedObjectHealth,
} from '@s4wave/core/sobject/sobject.pb.js'
import type {
  OrganizationRootStateInfo,
  OrgInviteInfo,
  OrgMemberInfo,
  SharedObjectMutationPermission,
  WatchOrganizationStateResponse,
} from '@s4wave/sdk/provider/spacewave/spacewave.pb.js'
import type { Session } from '@s4wave/sdk/session/session.js'
import {
  SessionContext,
  useSessionNavigate,
} from '@s4wave/web/contexts/resource-contexts.js'
import {
  InspectorLensTabs,
  type InspectorLens,
} from '@s4wave/web/frame/InspectorLensTabs.js'
import { useContainerDensity } from '@s4wave/web/hooks/useContainerDensity.js'
import { cn } from '@s4wave/web/style/utils.js'
import { FactList, FactRow } from '@s4wave/web/ui/FactList.js'
import { DashboardButton } from '@s4wave/web/ui/DashboardButton.js'
import { LoadingCard } from '@s4wave/web/ui/loading/LoadingCard.js'
import {
  SettingsCard,
  SettingsRow,
  SettingsSection,
} from '@s4wave/web/ui/SettingsSection.js'
import {
  useStateAtom,
  useStateNamespace,
} from '@s4wave/web/state/persist-store.js'
import { toast } from '@s4wave/web/ui/toast.js'

import {
  ORG_DETAILS_LENS_KEY,
  ORG_DETAILS_NAMESPACE,
  ORG_ROLE_OWNER,
  type OrgDetailsLens,
} from './org-constants.js'
import { OrgMemberList } from './OrgMemberList.js'
import { OrgInviteSection } from './OrgInviteSection.js'
import { OrgActionsSection } from './OrgActionsSection.js'
import { OrgBillingSection } from './OrgBillingSection.js'

export interface OrganizationDetailsProps {
  orgId: string
  orgState: WatchOrganizationStateResponse | null
  orgName?: string
  degraded?: boolean
  isOwner: boolean
  onCloseClick?: () => void
}

function getRoleLabel(role?: string): string {
  if (role === ORG_ROLE_OWNER) return 'Owner'
  return 'Member'
}

/** orgIdentity resolves the display name and role label of the organization. */
function orgIdentity(
  info: WatchOrganizationStateResponse['organization'],
  fallbackOrgName: string | undefined,
  isOwner: boolean,
): { orgName: string; roleLabel: string } {
  return {
    orgName: info?.displayName || fallbackOrgName || 'Organization',
    roleLabel: getRoleLabel(
      info?.role ?? (isOwner ? ORG_ROLE_OWNER : 'org:member'),
    ),
  }
}

function getRecoverySummary(health?: SharedObjectHealth | null): {
  tone: 'loading' | 'degraded' | 'closed'
  title: string
  description: string
  hint: string
} {
  if (!health) {
    return {
      tone: 'closed',
      title: 'Organization root shared object unavailable',
      description:
        'The organization dashboard is running in degraded mode because the org root shared object could not load.',
      hint: 'Repair retries the normal recovery path. Reinitialize is destructive and rewrites the same shared object id in place.',
    }
  }

  if (health.status === SharedObjectHealthStatus.LOADING) {
    return {
      tone: 'loading',
      title: 'Checking organization root shared object',
      description:
        'Alpha is still verifying and mounting the organization root shared object.',
      hint: '',
    }
  }

  if (
    health.commonReason ===
    SharedObjectHealthCommonReason.INITIAL_STATE_REJECTED
  ) {
    return {
      tone: 'closed',
      title: 'Organization root initial state rejected',
      description:
        'The organization root failed verification, so Alpha kept the dashboard available in degraded mode instead of looping.',
      hint: 'Repair retries owner-side recovery on the current shared object id. Reinitialize discards the broken state and reseeds the same id in place.',
    }
  }

  if (health.commonReason === SharedObjectHealthCommonReason.BLOCK_NOT_FOUND) {
    return {
      tone: 'closed',
      title: 'Organization root data missing',
      description:
        'A required block for the organization root shared object could not be found.',
      hint: 'Retry if replication may still be catching up. Otherwise repair or reinitialize the organization root.',
    }
  }

  if (health.status === SharedObjectHealthStatus.DEGRADED) {
    return {
      tone: 'degraded',
      title: 'Organization root degraded',
      description:
        'The organization root is partially available, but Alpha detected a recoverable problem.',
      hint: 'Use repair first when you want Alpha to retry the normal recovery path without discarding the current state.',
    }
  }

  return {
    tone: 'closed',
    title: 'Organization root shared object unavailable',
    description:
      'Alpha could not mount the organization root shared object, so the dashboard stays available in degraded mode.',
    hint: 'Repair retries the normal owner recovery path. Reinitialize is destructive and rewrites the same shared object id in place.',
  }
}

function getRecoveryPermission(
  permission: SharedObjectMutationPermission | null | undefined,
  isOwner: boolean,
): SharedObjectMutationPermission {
  if (permission) {
    return permission
  }
  return {
    canRepair: isOwner,
    canReinitialize: isOwner,
    disabledReason: isOwner
      ? ''
      : 'Only organization owners can repair or reinitialize this shared object.',
  }
}

/**
 * tolerateNotFound runs a removal and reports a not-found failure as already
 * done, since the watched org state will drop the entry on its own.
 */
async function tolerateNotFound(
  run: () => Promise<unknown>,
  alreadyDoneMessage: string,
) {
  try {
    await run()
  } catch (err) {
    const msg = err instanceof Error ? err.message : ''
    if (msg.toLowerCase().includes('not found')) {
      toast.info(alreadyDoneMessage, { duration: 3000 })
      return
    }
    throw err
  }
}

/** recoveryToneClasses maps a recovery tone to its card and icon colors. */
const recoveryToneClasses = {
  loading: {
    card: 'border-foreground/6 bg-background-card/30',
    icon: 'bg-foreground/5',
  },
  degraded: {
    card: 'border-warning/20 bg-warning/5',
    icon: 'bg-warning/10',
  },
  closed: {
    card: 'border-destructive/20 bg-destructive/5',
    icon: 'bg-destructive/10',
  },
} as const

type RecoverySummary = ReturnType<typeof getRecoverySummary>

/** RecoveryToneIcon renders the icon for a recovery tone. */
function RecoveryToneIcon({ tone }: { tone: RecoverySummary['tone'] }) {
  if (tone === 'loading') return <Spinner variant="foreground" />
  if (tone === 'degraded') {
    return <LuTriangleAlert aria-hidden className="text-warning size-4" />
  }
  return <LuShieldAlert aria-hidden className="text-destructive size-4" />
}

/** RecoverySummaryCard renders the health of the org root object, tinted by
 * how far it is from loading. */
function RecoverySummaryCard({
  summary,
  healthError,
}: {
  summary: RecoverySummary
  healthError?: string
}) {
  const classes = recoveryToneClasses[summary.tone]
  return (
    <div className={cn('rounded-lg border px-3.5 py-3', classes.card)}>
      <div className="flex items-start gap-3">
        <div
          className={cn(
            'flex size-7 shrink-0 items-center justify-center rounded-md',
            classes.icon,
          )}
        >
          <RecoveryToneIcon tone={summary.tone} />
        </div>
        <div className="min-w-0 flex-1">
          <h3 className="text-foreground text-xs font-medium">
            {summary.title}
          </h3>
          <p className="text-foreground-alt mt-1 max-w-prose text-xs leading-relaxed">
            {summary.description}
          </p>
          {healthError && (
            <p className="text-foreground-alt mt-2 font-mono text-xs break-words whitespace-pre-wrap">
              {healthError}
            </p>
          )}
        </div>
      </div>
    </div>
  )
}

/** useRecoveryAction runs repair or reinitialize on the org root object. */
function useRecoveryAction(session: Session | null, sharedObjectId: string) {
  const [pending, setPending] = useState<'repair' | 'reinitialize' | null>(null)
  const [error, setError] = useState('')

  const run = useCallback(
    async (kind: 'repair' | 'reinitialize') => {
      if (!session || !sharedObjectId || pending) return
      setPending(kind)
      setError('')
      try {
        if (kind === 'repair') {
          const resp =
            await session.spacewave.repairSharedObject(sharedObjectId)
          if (resp.credentialRequired) {
            setError('Shared object recovery requires entity credentials')
          }
        } else {
          await session.spacewave.reinitializeSharedObject(sharedObjectId)
        }
      } catch (err) {
        setError(err instanceof Error ? err.message : 'Action failed')
      } finally {
        setPending(null)
      }
    },
    [pending, sharedObjectId, session],
  )

  return { pending, error, run }
}

/** ReinitializeConfirm asks the owner to confirm the destructive
 * reinitialize, as the last row of the Repair card. */
function ReinitializeConfirm({
  onCancel,
  onConfirm,
}: {
  onCancel: () => void
  onConfirm: () => void
}) {
  return (
    <div role="alert" className="bg-destructive/5 px-3.5 py-3">
      <h3 className="text-destructive text-xs font-medium">
        Reinitialize the organization root?
      </h3>
      <p className="text-foreground-alt mt-1 text-xs leading-relaxed">
        This discards its current state and reseeds the same shared object in
        place. It cannot be undone.
      </p>
      <div className="mt-3 flex flex-wrap gap-2">
        <DashboardButton
          icon={<LuX aria-hidden className="size-3.5" />}
          onClick={onCancel}
        >
          Cancel
        </DashboardButton>
        <DashboardButton
          icon={<LuShieldAlert aria-hidden className="size-3.5" />}
          onClick={onConfirm}
          variant="destructive"
        >
          Reinitialize
        </DashboardButton>
      </div>
    </div>
  )
}

/** OrgRecoveryLens shows the org root's health, the repair and reinitialize
 * rows, and the shared object ID they act on. A person who cannot repair
 * reads why under the Repair heading. */
function OrgRecoveryLens({
  orgId,
  rootState,
  isOwner,
}: {
  orgId: string
  rootState?: OrganizationRootStateInfo
  isOwner: boolean
}) {
  const session = SessionContext.useContext().value
  const sharedObjectId = rootState?.sharedObjectId || orgId
  const permission = getRecoveryPermission(
    rootState?.mutationPermission,
    isOwner,
  )
  const { pending, error, run } = useRecoveryAction(session, sharedObjectId)
  const [confirming, setConfirming] = useState(false)
  const summary = getRecoverySummary(rootState?.health)
  const blockedReason =
    !permission.canRepair || !permission.canReinitialize
      ? permission.disabledReason || undefined
      : undefined

  return (
    <div className="space-y-6">
      <SettingsSection title="Health">
        <RecoverySummaryCard
          summary={summary}
          healthError={rootState?.health?.error}
        />
      </SettingsSection>

      <SettingsSection
        title="Repair"
        description={blockedReason ?? (summary.hint || undefined)}
      >
        <SettingsCard>
          <SettingsRow
            title="Repair"
            description={error || 'Retry and keep the current state.'}
            failed={!!error}
            action={
              <DashboardButton
                icon={<LuRefreshCw aria-hidden className="size-3.5" />}
                onClick={() => {
                  setConfirming(false)
                  void run('repair')
                }}
                disabled={!!pending || !permission.canRepair}
                className="w-full justify-center"
              >
                {pending === 'repair' ? 'Repairing…' : 'Repair'}
              </DashboardButton>
            }
          />
          <SettingsRow
            title="Reinitialize"
            description="Discard the broken state and reseed it."
            action={
              <DashboardButton
                variant="destructive"
                icon={<LuShieldAlert aria-hidden className="size-3.5" />}
                onClick={() => setConfirming(true)}
                disabled={!!pending || !permission.canReinitialize}
                className="w-full justify-center"
              >
                {pending === 'reinitialize' ? 'Working…' : 'Reinitialize…'}
              </DashboardButton>
            }
          />
          {confirming && (
            <ReinitializeConfirm
              onCancel={() => setConfirming(false)}
              onConfirm={() => {
                setConfirming(false)
                void run('reinitialize')
              }}
            />
          )}
        </SettingsCard>
      </SettingsSection>

      <SettingsSection title="Details">
        <SettingsCard>
          <div className="px-3.5 py-1.5">
            <FactList>
              <FactRow label="Object ID" value={sharedObjectId} />
            </FactList>
          </div>
        </SettingsCard>
      </SettingsSection>
    </div>
  )
}

/** useUsernameInvite sends an org invite to a Spacewave username. */
function useUsernameInvite(session: Session | null, orgId: string) {
  const [username, setUsername] = useState('')
  const [pending, setPending] = useState(false)
  const [sent, setSent] = useState(false)

  const change = useCallback((next: string) => {
    setUsername(next)
    setSent(false)
  }, [])

  const submit = useCallback(async () => {
    const target = username.trim()
    if (!session || !target || pending) return
    setPending(true)
    setSent(false)
    try {
      await session.spacewave.createOrganizationTargetedInvitationByUsername(
        target,
        orgId,
        'org:member',
      )
      setUsername('')
      setSent(true)
    } finally {
      setPending(false)
    }
  }, [session, orgId, username, pending])

  return { username, pending, sent, change, submit }
}

/** usernameInviteLabel returns the invite button label for its state. */
function usernameInviteLabel(pending: boolean, sent: boolean): string {
  if (pending) return 'Sending…'
  return sent ? 'Sent' : 'Invite'
}

/** UsernameInviteForm is the card row that invites a Spacewave username. */
function UsernameInviteForm({
  session,
  orgId,
}: {
  session: Session | null
  orgId: string
}) {
  const inputId = useId()
  const invite = useUsernameInvite(session, orgId)

  return (
    <form
      className="px-3.5 py-3"
      onSubmit={(e) => {
        e.preventDefault()
        void invite.submit()
      }}
    >
      <label
        htmlFor={inputId}
        className="text-foreground mb-1.5 block text-xs font-medium select-none"
      >
        Spacewave username
      </label>
      <div className="flex gap-3">
        <input
          id={inputId}
          value={invite.username}
          onChange={(e) => invite.change(e.target.value)}
          autoComplete="off"
          className={cn(
            'border-foreground/20 bg-background/30 text-foreground min-h-7 min-w-0 flex-1 rounded-md border px-2 py-1 font-mono text-xs transition-colors outline-none',
            'focus:border-brand/50',
          )}
        />
        <div className="flex w-24 shrink-0 justify-end">
          <DashboardButton
            type="submit"
            variant="primary"
            icon={<LuUserPlus aria-hidden className="size-3.5" />}
            disabled={invite.pending || !invite.username.trim() || !session}
            className="w-full justify-center"
          >
            {usernameInviteLabel(invite.pending, invite.sent)}
          </DashboardButton>
        </div>
      </div>
    </form>
  )
}

/** OrgMembersLens lists the members, and for owners the invite form and
 * invite links. */
function OrgMembersLens({
  orgId,
  members,
  invites,
  isOwner,
}: {
  orgId: string
  members: OrgMemberInfo[]
  invites: OrgInviteInfo[]
  isOwner: boolean
}) {
  const session = SessionContext.useContext().value
  const [creatingInvite, setCreatingInvite] = useState(false)

  const handleRemoveMember = useCallback(
    async (memberId: string) => {
      if (!session) return
      await tolerateNotFound(
        () => session.spacewave.removeOrgMember(orgId, memberId),
        'Member already removed. Refreshing...',
      )
    },
    [session, orgId],
  )

  const handleCreateInvite = useCallback(async () => {
    if (!session || creatingInvite) return
    setCreatingInvite(true)
    try {
      await session.spacewave.createOrgInvite({ orgId, type: 'code' })
    } finally {
      setCreatingInvite(false)
    }
  }, [session, creatingInvite, orgId])

  const handleRevokeInvite = useCallback(
    async (inviteId: string) => {
      if (!session) return
      await tolerateNotFound(
        () => session.spacewave.revokeOrgInvite(orgId, inviteId),
        'Invite already revoked. Refreshing...',
      )
    },
    [session, orgId],
  )

  return (
    <div className="space-y-6">
      <SettingsSection
        title="Members"
        description={`${members.length} ${members.length === 1 ? 'member' : 'members'}`}
      >
        <SettingsCard>
          <OrgMemberList
            members={members}
            isOwner={isOwner}
            onRemove={handleRemoveMember}
          />
        </SettingsCard>
      </SettingsSection>

      {isOwner && (
        <SettingsSection title="Invite by username">
          <SettingsCard>
            <UsernameInviteForm session={session} orgId={orgId} />
          </SettingsCard>
        </SettingsSection>
      )}

      {isOwner && (
        <SettingsSection
          title="Invite links"
          description="Anyone with a link can join."
          action={
            <DashboardButton
              icon={<LuLink aria-hidden className="size-3.5" />}
              onClick={() => void handleCreateInvite()}
              disabled={creatingInvite || !session}
            >
              {creatingInvite ? 'Creating…' : 'Create link'}
            </DashboardButton>
          }
        >
          <SettingsCard>
            <OrgInviteSection invites={invites} onRevoke={handleRevokeInvite} />
          </SettingsCard>
        </SettingsSection>
      )}
    </div>
  )
}

/** focusInput focuses the input when it mounts. */
function focusInput(node: HTMLInputElement | null) {
  node?.focus()
}

/** useOrgRename edits and saves the organization display name. */
function useOrgRename(session: Session | null, orgId: string, orgName: string) {
  const [value, setValue] = useState('')
  const [renaming, setRenaming] = useState(false)
  const [saving, setSaving] = useState(false)

  const start = useCallback(() => {
    setValue(orgName)
    setRenaming(true)
  }, [orgName])

  const cancel = useCallback(() => {
    setRenaming(false)
    setValue('')
  }, [])

  const save = useCallback(async () => {
    if (!session || saving || value.trim() === orgName) return
    setSaving(true)
    try {
      await session.spacewave.updateOrganization(orgId, value.trim())
      setRenaming(false)
    } finally {
      setSaving(false)
    }
  }, [session, orgId, value, orgName, saving])

  return { value, renaming, saving, setValue, start, cancel, save }
}

/** OrgNameRow shows the display name with Rename, and while renaming its
 * input with Save and Cancel. */
function OrgNameRow({ orgId, orgName }: { orgId: string; orgName: string }) {
  const inputId = useId()
  const session = SessionContext.useContext().value
  const rename = useOrgRename(session, orgId, orgName)

  if (!rename.renaming) {
    return (
      <SettingsRow
        title="Display name"
        description={orgName}
        action={
          <DashboardButton
            icon={<LuPencil aria-hidden className="size-3.5" />}
            onClick={rename.start}
            className="w-full justify-center"
          >
            Rename
          </DashboardButton>
        }
      />
    )
  }

  return (
    <div className="px-3.5 py-3">
      <label
        htmlFor={inputId}
        className="text-foreground mb-1.5 block text-xs font-medium select-none"
      >
        Display name
      </label>
      <div className="flex items-center gap-2">
        <input
          ref={focusInput}
          id={inputId}
          type="text"
          value={rename.value}
          onChange={(e) => rename.setValue(e.target.value)}
          onKeyDown={(e) => {
            if (e.nativeEvent.isComposing) return
            if (e.key === 'Enter') void rename.save()
            if (e.key === 'Escape') rename.cancel()
          }}
          className={cn(
            'border-foreground/20 bg-background/30 text-foreground min-h-7 min-w-0 flex-1 rounded-md border px-2 py-1 text-xs transition-colors outline-none',
            'focus:border-brand/50',
          )}
        />
        <DashboardButton
          icon={<LuX aria-hidden className="size-3.5" />}
          onClick={rename.cancel}
          disabled={rename.saving}
        >
          Cancel
        </DashboardButton>
        <DashboardButton
          variant="primary"
          icon={<LuSave aria-hidden className="size-3.5" />}
          onClick={() => void rename.save()}
          disabled={rename.saving || rename.value.trim() === orgName}
        >
          {rename.saving ? 'Saving…' : 'Save'}
        </DashboardButton>
      </div>
    </div>
  )
}

/** LeaveOrgRow lets a member leave the organization. */
function LeaveOrgRow({ orgId }: { orgId: string }) {
  const session = SessionContext.useContext().value
  const navigateSession = useSessionNavigate()
  const [leaving, setLeaving] = useState(false)
  const [error, setError] = useState('')

  const handleLeave = useCallback(async () => {
    if (!session || leaving) return
    setLeaving(true)
    setError('')
    try {
      await session.spacewave.leaveOrganization(orgId)
      navigateSession({ path: '' })
    } catch (err) {
      setError(err instanceof Error ? err.message : 'Failed to leave')
      setLeaving(false)
    }
  }, [session, leaving, orgId, navigateSession])

  return (
    <SettingsSection title="Membership">
      <SettingsCard>
        <SettingsRow
          title="Leave organization"
          description={error || 'You lose access to its spaces.'}
          failed={!!error}
          action={
            <DashboardButton
              variant="destructive"
              icon={<LuLogOut aria-hidden className="size-3.5" />}
              onClick={() => void handleLeave()}
              disabled={leaving || !session}
              className="w-full justify-center"
            >
              {leaving ? 'Leaving…' : 'Leave'}
            </DashboardButton>
          }
        />
      </SettingsCard>
    </SettingsSection>
  )
}

/** OrgSettingsLens holds the owner's name row, the organization's details,
 * and Delete for owners or Leave for members. */
function OrgSettingsLens({
  orgId,
  orgName,
  roleLabel,
  isOwner,
  canLeave,
  spaceCount,
}: {
  orgId: string
  orgName: string
  roleLabel: string
  isOwner: boolean
  canLeave: boolean
  // spaceCount is the number of org spaces, or undefined before the org
  // state arrives, when Delete stays hidden.
  spaceCount?: number
}) {
  return (
    <div className="space-y-6">
      {isOwner && spaceCount != null && (
        <SettingsSection title="General">
          <SettingsCard>
            <OrgNameRow orgId={orgId} orgName={orgName} />
          </SettingsCard>
        </SettingsSection>
      )}

      <SettingsSection title="Details">
        <SettingsCard>
          <div className="px-3.5 py-1.5">
            <FactList>
              <FactRow label="Organization ID" value={orgId} />
              <FactRow
                label="Your role"
                value={roleLabel}
                kind="text"
                control={null}
              />
            </FactList>
          </div>
        </SettingsCard>
      </SettingsSection>

      {canLeave && <LeaveOrgRow orgId={orgId} />}

      {isOwner && spaceCount != null && (
        <OrgActionsSection
          orgId={orgId}
          displayName={orgName}
          spaceCount={spaceCount}
        />
      )}
    </div>
  )
}

/** OrgLoading renders the placeholder shown until the org state arrives. */
function OrgLoading() {
  return (
    <div className="bg-background-primary flex h-full w-full flex-1 items-center justify-center p-6">
      <div className="w-full max-w-sm">
        <LoadingCard
          view={{
            state: 'active',
            title: 'Loading organization',
            detail: 'Reading the organization state and sharing details.',
          }}
        />
      </div>
    </div>
  )
}

// OrganizationDetails is the Organization Inspector: lens tabs for Recovery
// (while the org root is degraded), Members with invites, Billing (owners),
// and Settings, each drawn as titled settings sections. A lens reads only
// once selected.
export function OrganizationDetails({
  orgId,
  orgState,
  orgName: fallbackOrgName,
  degraded = false,
  isOwner,
  onCloseClick,
}: OrganizationDetailsProps) {
  const { ref: containerRef, density } = useContainerDensity()
  const compact = density === 'compact'
  const ns = useStateNamespace(ORG_DETAILS_NAMESPACE)
  const [storedLens, setLens] = useStateAtom<OrgDetailsLens>(
    ns,
    ORG_DETAILS_LENS_KEY,
    degraded ? 'recovery' : 'members',
  )

  const info = orgState?.organization
  const { orgName, roleLabel } = orgIdentity(info, fallbackOrgName, isOwner)

  if (!orgState && !degraded) {
    return <OrgLoading />
  }

  const lenses: InspectorLens<OrgDetailsLens>[] = []
  if (degraded) {
    lenses.push({
      id: 'recovery',
      label: 'Recovery',
      icon: <LuCircleAlert aria-hidden className="size-3.5" />,
      content: (
        <OrgRecoveryLens
          orgId={orgId}
          rootState={orgState?.rootState}
          isOwner={isOwner}
        />
      ),
    })
  }
  if (orgState) {
    lenses.push({
      id: 'members',
      label: 'Members',
      icon: <LuUsers aria-hidden className="size-3.5" />,
      content: (
        <OrgMembersLens
          orgId={orgId}
          members={orgState.members ?? []}
          invites={orgState.invites ?? []}
          isOwner={isOwner}
        />
      ),
    })
  }
  if (orgState && isOwner) {
    lenses.push({
      id: 'billing',
      label: 'Billing',
      icon: <LuCreditCard aria-hidden className="size-3.5" />,
      content: (
        <OrgBillingSection
          orgId={orgId}
          billingAccountId={info?.billingAccountId}
        />
      ),
    })
  }
  lenses.push({
    id: 'settings',
    label: 'Settings',
    icon: <LuSettings aria-hidden className="size-3.5" />,
    content: (
      <OrgSettingsLens
        orgId={orgId}
        orgName={orgName}
        roleLabel={roleLabel}
        isOwner={isOwner}
        canLeave={!isOwner && !!info}
        spaceCount={orgState ? (orgState.spaces?.length ?? 0) : undefined}
      />
    ),
  })
  // A stored lens this person or state lacks, such as Recovery once the
  // root heals, falls back to the first lens.
  const lens = lenses.some((l) => l.id === storedLens)
    ? storedLens
    : lenses[0].id

  return (
    <InspectorLensTabs
      shell={{
        containerRef,
        compact,
        icon: <LuBuilding2 />,
        title: orgName,
        scope: roleLabel,
        onClose: onCloseClick,
      }}
      lenses={lenses}
      lens={lens}
      onLensChange={setLens}
    />
  )
}
