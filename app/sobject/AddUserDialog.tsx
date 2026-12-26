import {
  useCallback,
  useEffect,
  useId,
  useMemo,
  useReducer,
  useRef,
  useState,
} from 'react'
import {
  LuBuilding2,
  LuCheck,
  LuCopy,
  LuLink,
  LuQrCode,
  LuSearch,
  LuUserPlus,
} from 'react-icons/lu'

import {
  SOInviteMessage,
  SOParticipantRole,
} from '@s4wave/core/sobject/sobject.pb.js'
import type { CreateSpaceInviteResponse } from '@s4wave/sdk/session/session.pb.js'
import type { Session } from '@s4wave/sdk/session/session.js'
import type { OrgMemberInfo } from '@s4wave/sdk/provider/spacewave/spacewave.pb.js'
import { useResourceValue } from '@aptre/bldr-sdk/hooks/useResource.js'
import { SessionContext } from '@s4wave/web/contexts/resource-contexts.js'
import { SpaceContainerContext } from '@s4wave/web/contexts/space-container-context.js'
import { cn } from '@s4wave/web/style/utils.js'
import {
  Dialog,
  DialogContent,
  DialogDescription,
  DialogHeader,
  DialogTitle,
} from '@s4wave/web/ui/dialog.js'
import { SegmentedControl } from '@s4wave/web/ui/SegmentedControl.js'
import {
  Tabs,
  TabsContent,
  TabsList,
  TabsTrigger,
} from '@s4wave/web/ui/tabs.js'

import { base58Encode } from '@s4wave/app/provider/spacewave/keypair-utils.js'
import { buildInviteLink } from '@s4wave/app/urls.js'
import { useCloudProviderConfig } from '@s4wave/app/provider/spacewave/useSpacewaveAuth.js'

export interface AddUserDialogProps {
  open: boolean
  onOpenChange: (open: boolean) => void
  spaceName: string
  spaceId: string
  isCloudProvider?: boolean
  orgId?: string
  orgMembers?: OrgMemberInfo[]
  orgMembersLoading?: boolean
}

// InviteRole is what an invited person may do in the Space.
type InviteRole = 'reader' | 'writer'

// inviteRoles are the choices of the dialog's access control.
const inviteRoles = [
  { value: 'reader', label: 'Can view' },
  { value: 'writer', label: 'Can edit' },
] as const

// participantRoles maps each invite role to the role its acceptance grants.
const participantRoles: Record<InviteRole, SOParticipantRole> = {
  reader: SOParticipantRole.SOParticipantRole_READER,
  writer: SOParticipantRole.SOParticipantRole_WRITER,
}

// InviteLimits bound a code or link, like the CLI's --max-uses and --expires.
interface InviteLimits {
  // maxUses is the typed number of joins, blank or 0 for no limit.
  maxUses: string
  // expiresInHours is the time until the invite expires, 0 for never.
  expiresInHours: number
}

const defaultLimits: InviteLimits = { maxUses: '1', expiresInHours: 24 }

// expiryOptions are the lifetimes the dialog offers.
const expiryOptions = [
  { hours: 1, label: '1 hour' },
  { hours: 24, label: '24 hours' },
  { hours: 7 * 24, label: '7 days' },
  { hours: 30 * 24, label: '30 days' },
  { hours: 0, label: 'Never' },
]

// parseMaxUses returns the typed limit, 0 for none, or null when it is not a
// whole number an invite can hold.
function parseMaxUses(text: string): number | null {
  const typed = text.trim()
  if (!/^\d*$/.test(typed)) return null
  const uses = Number(typed)
  return uses <= 0xffffffff ? uses : null
}

interface InviteState {
  role: InviteRole
  limits: InviteLimits
  inviteResp: CreateSpaceInviteResponse | null
  creating: boolean
  error: string | undefined
  copied: boolean
  username: string
  usernameSent: boolean
}

type InviteAction =
  | { type: 'reset' }
  | { type: 'role'; role: InviteRole }
  | { type: 'limits'; limits: Partial<InviteLimits> }
  | { type: 'creating' }
  | { type: 'created'; resp: CreateSpaceInviteResponse }
  | { type: 'error'; message: string }
  | { type: 'copied' }
  | { type: 'uncopied' }
  | { type: 'copy_error' }
  | { type: 'username'; value: string }
  | { type: 'usernameSent' }

const initialState: InviteState = {
  role: 'writer',
  limits: defaultLimits,
  inviteResp: null,
  creating: false,
  error: undefined,
  copied: false,
  username: '',
  usernameSent: false,
}

function reducer(state: InviteState, action: InviteAction): InviteState {
  switch (action.type) {
    case 'reset':
      return initialState
    case 'role':
      // An invite grants the role it was created with, so a new role starts
      // over and the shown invite never disagrees with the choice.
      return {
        ...initialState,
        role: action.role,
        limits: state.limits,
        username: state.username,
      }
    case 'limits':
      // An invite keeps the limits it was created with, so new limits start
      // over too.
      return {
        ...initialState,
        role: state.role,
        limits: { ...state.limits, ...action.limits },
        username: state.username,
      }
    case 'creating':
      return { ...state, creating: true, error: undefined }
    case 'created':
      return { ...state, creating: false, inviteResp: action.resp }
    case 'error':
      return { ...state, creating: false, error: action.message }
    case 'copied':
      return { ...state, copied: true, error: undefined }
    case 'uncopied':
      return { ...state, copied: false }
    case 'copy_error':
      return {
        ...state,
        copied: false,
        error: 'Could not copy to the clipboard',
      }
    case 'username':
      return {
        ...state,
        username: action.value,
        usernameSent: false,
        error: undefined,
      }
    case 'usernameSent':
      return { ...state, creating: false, usernameSent: true }
  }
}

function getOrgMemberPrimaryLabel(member: OrgMemberInfo): string {
  return member.entityId || member.subjectId || 'Unknown member'
}

function getOrgMemberSecondaryLabel(member: OrgMemberInfo): string {
  if (member.entityId && member.subjectId) return member.subjectId
  return ''
}

/** inputClass styles the read-only and text inputs of the invite tabs. */
const inputClass = cn(
  'border-foreground/10 bg-background-card/30 text-foreground placeholder:text-foreground-alt/60 w-full rounded-md border px-3 py-2 text-sm font-mono outline-none transition-colors duration-150',
  'focus:border-foreground/30',
)

const actionButtonClass = cn(
  'border-foreground/10 bg-background-card/20 flex w-full items-center justify-center gap-2 rounded-md border px-4 py-2 text-sm transition-all duration-150',
  'hover:border-foreground/12 hover:bg-background-card/50',
  'disabled:cursor-not-allowed disabled:opacity-50',
)

const successActionClass = cn(
  'border-success/30 bg-success/5 text-success',
  'hover:border-success/40 hover:bg-success/10',
)

/**
 * useInviteFlow owns the invite state of the dialog: creating a code or link,
 * sending a username invite, and copying the result to the clipboard.
 */
function useInviteFlow(
  session: Session | null | undefined,
  spaceId: string,
  isCloudProvider: boolean,
) {
  const cloudProviderConfig = useCloudProviderConfig()
  const [state, dispatch] = useReducer(reducer, initialState)
  const copyGenerationRef = useRef(0)
  const copyTimerRef = useRef<ReturnType<typeof setTimeout> | null>(null)
  const mountedRef = useRef(true)

  useEffect(() => {
    mountedRef.current = true
    return () => {
      mountedRef.current = false
      copyGenerationRef.current += 1
      if (copyTimerRef.current != null) clearTimeout(copyTimerRef.current)
    }
  }, [])

  const reset = useCallback(() => dispatch({ type: 'reset' }), [])

  const setRole = useCallback(
    (role: InviteRole) => dispatch({ type: 'role', role }),
    [],
  )

  const setLimits = useCallback(
    (limits: Partial<InviteLimits>) => dispatch({ type: 'limits', limits }),
    [],
  )

  const setUsername = useCallback(
    (value: string) => dispatch({ type: 'username', value }),
    [],
  )

  const maxUses = parseMaxUses(state.limits.maxUses)
  const { expiresInHours } = state.limits
  const createInvite = useCallback(async () => {
    if (!session || maxUses === null) return
    dispatch({ type: 'creating' })
    try {
      const resp = await session.createSpaceInvite({
        spaceId,
        role: participantRoles[state.role],
        maxUses,
        expiresAt: expiresInHours
          ? new Date(Date.now() + expiresInHours * 60 * 60 * 1000)
          : undefined,
      })
      dispatch({ type: 'created', resp })
    } catch (err) {
      dispatch({
        type: 'error',
        message: err instanceof Error ? err.message : 'Failed to create invite',
      })
    }
  }, [session, spaceId, state.role, maxUses, expiresInHours])

  const sendUsernameInvite = useCallback(async () => {
    const username = state.username.trim()
    if (!session || !username || !isCloudProvider) return
    dispatch({ type: 'creating' })
    try {
      await session.spacewave.createSpaceTargetedInvitationByUsername(
        username,
        spaceId,
        state.role,
      )
      dispatch({ type: 'usernameSent' })
    } catch (err) {
      dispatch({
        type: 'error',
        message:
          err instanceof Error ? err.message : 'Failed to send username invite',
      })
    }
  }, [isCloudProvider, session, spaceId, state.role, state.username])

  const inviteLink = useMemo(() => {
    if (!state.inviteResp?.inviteMessage) return ''
    const encoded = base58Encode(
      SOInviteMessage.toBinary(state.inviteResp.inviteMessage),
    )
    return buildInviteLink(cloudProviderConfig?.publicBaseUrl, encoded)
  }, [state.inviteResp, cloudProviderConfig?.publicBaseUrl])

  const copy = useCallback(async (text: string) => {
    const generation = ++copyGenerationRef.current
    if (copyTimerRef.current != null) clearTimeout(copyTimerRef.current)
    try {
      await navigator.clipboard.writeText(text)
      if (!mountedRef.current || generation !== copyGenerationRef.current)
        return
      dispatch({ type: 'copied' })
      copyTimerRef.current = setTimeout(() => {
        if (!mountedRef.current || generation !== copyGenerationRef.current)
          return
        dispatch({ type: 'uncopied' })
        copyTimerRef.current = null
      }, 2000)
    } catch {
      if (!mountedRef.current || generation !== copyGenerationRef.current)
        return
      dispatch({ type: 'copy_error' })
    }
  }, [])

  return {
    ...state,
    hasSession: !!session,
    // maxUses is the limit of a new invite, or null when it is not valid.
    maxUses,
    canCreate: !!session && !state.creating && maxUses !== null,
    shortCode: state.inviteResp?.shortCode ?? '',
    inviteLink,
    reset,
    setRole,
    setLimits,
    setUsername,
    createInvite,
    sendUsernameInvite,
    copy,
  }
}

type InviteFlow = ReturnType<typeof useInviteFlow>

/** useOrgMemberSource resolves the org members shown in the Org Members tab. */
function useOrgMemberSource(
  orgId: string | undefined,
  orgMembers: OrgMemberInfo[] | undefined,
  orgMembersLoading: boolean | undefined,
) {
  const spaceContainer = SpaceContainerContext.useContextSafe()
  const effectiveOrgId = orgId ?? ''

  return {
    hasOrgTab: effectiveOrgId.length > 0,
    members: orgMembers ?? spaceContainer?.orgState?.members ?? [],
    loading:
      orgMembersLoading ?? (!!effectiveOrgId && !spaceContainer?.orgState),
  }
}

/** defaultTabFor picks the invite tab shown when the dialog opens. */
function defaultTabFor(hasOrgTab: boolean, isCloudProvider: boolean): string {
  if (hasOrgTab) return 'members'
  return isCloudProvider ? 'username' : 'link'
}

/** InviteCopyButton copies the invite text and flashes a copied state. */
function InviteCopyButton({
  copied,
  label,
  onClick,
}: {
  copied: boolean
  label: string
  onClick: () => void
}) {
  return (
    <button
      type="button"
      onClick={onClick}
      className={cn(actionButtonClass, copied && successActionClass)}
    >
      {copied ? (
        <>
          <LuCheck className="size-3.5" />
          Copied
        </>
      ) : (
        <>
          <LuCopy className="size-3.5" />
          {label}
        </>
      )}
    </button>
  )
}

/** InviteLimitFields edits how often and how long a new code or link works. */
function InviteLimitFields({ flow }: { flow: InviteFlow }) {
  const maxUsesId = useId()
  const expiresId = useId()
  const labelClass = 'text-foreground-alt mb-1.5 block text-xs select-none'

  return (
    <div className="mb-3 grid grid-cols-2 gap-3">
      <div>
        <label htmlFor={maxUsesId} className={labelClass}>
          Max uses
        </label>
        <input
          id={maxUsesId}
          inputMode="numeric"
          value={flow.limits.maxUses}
          onChange={(e) => flow.setLimits({ maxUses: e.target.value })}
          placeholder="No limit"
          disabled={flow.creating}
          aria-invalid={flow.maxUses === null}
          className={cn(inputClass, 'aria-invalid:border-destructive h-9')}
        />
      </div>
      <div>
        <label htmlFor={expiresId} className={labelClass}>
          Expires after
        </label>
        <select
          id={expiresId}
          value={flow.limits.expiresInHours}
          onChange={(e) =>
            flow.setLimits({ expiresInHours: Number(e.target.value) })
          }
          disabled={flow.creating}
          className={cn(inputClass, 'h-9')}
        >
          {expiryOptions.map(({ hours, label }) => (
            <option key={hours} value={hours}>
              {label}
            </option>
          ))}
        </select>
      </div>
    </div>
  )
}

/** inviteLinkText says who can use a created link, for what and how long. */
function inviteLinkText(flow: InviteFlow, spaceName: string): string {
  // Name how many people can join.
  const uses = flow.maxUses ?? 0
  let who = `Up to ${uses} people`
  if (uses === 0) who = 'Anyone'
  if (uses === 1) who = 'One person'

  // Name when the link stops working.
  const { expiresInHours } = flow.limits
  const expiry = expiryOptions.find(({ hours }) => hours === expiresInHours)
  const end = expiresInHours
    ? `It expires in ${expiry?.label}, or when you remove it in Members.`
    : 'It works until you remove it in Members.'
  const verb = flow.role === 'reader' ? 'view' : 'edit'
  return `${who} can use this link to ${verb} ${spaceName}. ${end}`
}

/** InviteCodeTab renders the short invite code and its copy action. */
function InviteCodeTab({ flow }: { flow: InviteFlow }) {
  const inviteCodeId = useId()

  if (flow.shortCode) {
    return (
      <div className="space-y-2">
        <label
          htmlFor={inviteCodeId}
          className="text-foreground-alt mb-1.5 block text-xs select-none"
        >
          Invite code
        </label>
        <input
          id={inviteCodeId}
          value={flow.shortCode}
          readOnly
          className={cn(inputClass, 'text-center text-lg tracking-widest')}
          onClick={(e) => (e.target as HTMLInputElement).select()}
        />
        <InviteCopyButton
          copied={flow.copied}
          label="Copy Code"
          onClick={() => void flow.copy(flow.shortCode)}
        />
      </div>
    )
  }

  if (flow.inviteResp) {
    return (
      <p className="text-foreground-alt text-xs">
        Could not register a short code. Use the Link tab instead.
      </p>
    )
  }

  return (
    <button
      type="button"
      onClick={() => void flow.createInvite()}
      disabled={!flow.canCreate}
      className={actionButtonClass}
    >
      {flow.creating ? 'Creating…' : 'Create Invite Code'}
    </button>
  )
}

/** InviteUsernameTab renders the username field and its send action. */
function InviteUsernameTab({ flow }: { flow: InviteFlow }) {
  const usernameInputId = useId()

  return (
    <div className="space-y-2">
      <label
        htmlFor={usernameInputId}
        className="text-foreground-alt mb-1.5 block text-xs select-none"
      >
        Spacewave username
      </label>
      <input
        id={usernameInputId}
        value={flow.username}
        onChange={(e) => flow.setUsername(e.target.value)}
        placeholder="alice"
        className={inputClass}
      />
      <button
        type="button"
        onClick={() => void flow.sendUsernameInvite()}
        disabled={flow.creating || !flow.hasSession || !flow.username.trim()}
        className={cn(
          actionButtonClass,
          flow.usernameSent && successActionClass,
        )}
      >
        {flow.usernameSent ? (
          <>
            <LuCheck className="size-3.5" />
            Sent
          </>
        ) : (
          <>
            <LuUserPlus className="size-3.5" />
            {flow.creating ? 'Sending…' : 'Send Invite'}
          </>
        )}
      </button>
    </div>
  )
}

/** InviteLinkTab renders the shareable invite link and its copy action. */
function InviteLinkTab({
  flow,
  spaceName,
}: {
  flow: InviteFlow
  spaceName: string
}) {
  const inviteLinkId = useId()

  return (
    <>
      {flow.inviteResp?.inviteMessage ? (
        <div className="space-y-2">
          <label
            htmlFor={inviteLinkId}
            className="text-foreground-alt block text-xs select-none"
          >
            {inviteLinkText(flow, spaceName)}
          </label>
          <input
            id={inviteLinkId}
            value={flow.inviteLink}
            readOnly
            className={inputClass}
            onClick={(e) => (e.target as HTMLInputElement).select()}
          />
          <InviteCopyButton
            copied={flow.copied}
            label="Copy Link"
            onClick={() => void flow.copy(flow.inviteLink)}
          />
        </div>
      ) : (
        <button
          type="button"
          onClick={() => void flow.createInvite()}
          disabled={!flow.canCreate}
          className={actionButtonClass}
        >
          {flow.creating ? 'Creating…' : 'Create Invite Link'}
        </button>
      )}
    </>
  )
}

/** AddUserTabList renders the tab triggers for the available invite methods. */
function AddUserTabList({
  hasOrgTab,
  isCloudProvider,
}: {
  hasOrgTab: boolean
  isCloudProvider: boolean
}) {
  return (
    <TabsList>
      {hasOrgTab && (
        <TabsTrigger value="members">
          <LuBuilding2 className="size-3.5" />
          Org Members
        </TabsTrigger>
      )}
      {isCloudProvider && (
        <TabsTrigger value="username">
          <LuUserPlus className="size-3.5" />
          Username
        </TabsTrigger>
      )}
      {isCloudProvider && (
        <TabsTrigger value="code">
          <LuQrCode className="size-3.5" />
          Code
        </TabsTrigger>
      )}
      <TabsTrigger value="link">
        <LuLink className="size-3.5" />
        Link
      </TabsTrigger>
    </TabsList>
  )
}

// AddUserDialog allows the space owner to share a space with other users.
export function AddUserDialog({
  open,
  onOpenChange,
  spaceName,
  spaceId,
  isCloudProvider = false,
  orgId,
  orgMembers,
  orgMembersLoading,
}: AddUserDialogProps) {
  const session = useResourceValue(SessionContext.useContext())
  const flow = useInviteFlow(session, spaceId, isCloudProvider)
  const orgSource = useOrgMemberSource(orgId, orgMembers, orgMembersLoading)
  const { reset } = flow
  const defaultTab = defaultTabFor(orgSource.hasOrgTab, isCloudProvider)

  const handleOpenChange = useCallback(
    (next: boolean) => {
      if (!next) reset()
      onOpenChange(next)
    },
    [onOpenChange, reset],
  )

  return (
    <Dialog open={open} onOpenChange={handleOpenChange}>
      <DialogContent>
        <DialogHeader>
          <DialogTitle>Add User</DialogTitle>
          <DialogDescription>
            Choose what they can do in {spaceName}, then invite them.
          </DialogDescription>
        </DialogHeader>

        <SegmentedControl<InviteRole>
          label="Access"
          options={inviteRoles}
          value={flow.role}
          onChange={flow.setRole}
          disabled={flow.creating}
        />

        <Tabs defaultValue={defaultTab} key={defaultTab}>
          {(orgSource.hasOrgTab || isCloudProvider) && (
            <AddUserTabList
              hasOrgTab={orgSource.hasOrgTab}
              isCloudProvider={isCloudProvider}
            />
          )}

          {orgSource.hasOrgTab && (
            <TabsContent value="members" variant="formTight">
              <OrgMembersTab
                session={session ?? null}
                spaceId={spaceId}
                members={orgSource.members}
                loading={orgSource.loading}
                isCloudProvider={isCloudProvider}
                role={flow.role}
              />
            </TabsContent>
          )}

          {isCloudProvider && (
            <>
              <TabsContent value="code" variant="formTight">
                <InviteLimitFields flow={flow} />
                <InviteCodeTab flow={flow} />
              </TabsContent>
              <TabsContent value="username" variant="formTight">
                <InviteUsernameTab flow={flow} />
              </TabsContent>
            </>
          )}

          <TabsContent value="link" variant="form">
            <InviteLimitFields flow={flow} />
            <InviteLinkTab flow={flow} spaceName={spaceName} />
          </TabsContent>
        </Tabs>

        {flow.error && (
          <p role="alert" className="text-destructive text-xs">
            {flow.error}
          </p>
        )}
      </DialogContent>
    </Dialog>
  )
}

// participantRoleNames records each role's name in the enrollment outcome text.
import { enrollOutcomeText } from './enroll-outcome-text.js'

interface OrgMembersTabProps {
  session: Session | null
  spaceId: string
  members: OrgMemberInfo[]
  loading?: boolean
  isCloudProvider: boolean
  // role is the access a chosen member gets.
  role: InviteRole
}

// OrgMembersTab renders the org member picker with search and enrollment.
function OrgMembersTab({
  session,
  spaceId,
  members,
  loading,
  isCloudProvider,
  role,
}: OrgMembersTabProps) {
  const [search, setSearch] = useState('')
  const [enrolling, setEnrolling] = useState<string | null>(null)
  const [enrolled, setEnrolled] = useState<Map<string, string>>(new Map())
  const [enrollError, setEnrollError] = useState<string | null>(null)

  const filtered = useMemo(() => {
    if (!search) return members
    const q = search.toLowerCase()
    return members.filter(
      (m) =>
        m.entityId?.toLowerCase().includes(q) ||
        m.subjectId?.toLowerCase().includes(q) ||
        m.roleId?.toLowerCase().includes(q),
    )
  }, [members, search])

  const handleEnroll = useCallback(
    async (accountId: string, name: string) => {
      if (!session || enrolling) return
      setEnrolling(accountId)
      setEnrollError(null)
      try {
        const resp = await session.spacewave.enrollSpaceMember(
          spaceId,
          accountId,
          participantRoles[role],
        )
        const results = resp.results ?? []
        if (results.length === 0) {
          throw new Error(
            `${accountId} has no active sessions. Use the Link tab to invite them instead.`,
          )
        }
        const failed = results.find((r) => r.error)
        if (failed?.error) {
          throw new Error(failed.error)
        }
        const outcome = enrollOutcomeText(name, results)
        if (!outcome) {
          throw new Error('Failed to enroll member')
        }
        setEnrolled((prev) => new Map(prev).set(accountId, outcome))
      } catch (err) {
        const msg =
          err instanceof Error ? err.message : 'Failed to enroll member'
        if (msg.includes('no participant peers') || msg.includes('no active')) {
          setEnrollError(
            `${accountId} has no active sessions. Use the Link tab to invite them instead.`,
          )
        } else {
          setEnrollError(msg)
        }
      } finally {
        setEnrolling(null)
      }
    },
    [session, spaceId, enrolling, role],
  )

  return (
    <>
      <p className="text-foreground-alt/60 text-xs">
        {isCloudProvider
          ? 'Choose someone already in this organization. Use Username, Code, or Link to share with anyone else.'
          : 'Choose someone already in this organization. Use Link to share with anyone else.'}
      </p>
      <div className="relative">
        <LuSearch className="text-foreground-alt/50 absolute top-2.5 left-2.5 size-3.5" />
        <input
          aria-label="Search org members"
          value={search}
          onChange={(e) => setSearch(e.target.value)}
          placeholder="Search org members…"
          className={cn(
            'border-foreground/20 bg-background/30 text-foreground placeholder:text-foreground-alt/60 w-full rounded-md border py-2 pr-3 pl-8 text-sm transition-colors outline-none',
            'focus:border-foreground/40',
          )}
        />
      </div>
      <div className="max-h-48 space-y-0.5 overflow-y-auto">
        {loading && filtered.length === 0 && (
          <p className="text-foreground-alt/60 py-2 text-center text-xs">
            Loading org members…
          </p>
        )}
        {!loading && filtered.length === 0 && (
          <p className="text-foreground-alt/60 py-2 text-center text-xs">
            {search ? 'No matching members' : 'No org members'}
          </p>
        )}
        {filtered.map((member) => {
          const accountId = member.subjectId ?? ''
          const primaryLabel = getOrgMemberPrimaryLabel(member)
          const secondaryLabel = getOrgMemberSecondaryLabel(member)
          const outcome = enrolled.get(accountId)
          const isEnrolled = outcome !== undefined
          const isEnrolling = enrolling === accountId
          return (
            <button
              type="button"
              key={member.id}
              disabled={isEnrolled || isEnrolling || !session}
              onClick={() => void handleEnroll(accountId, primaryLabel)}
              className={cn(
                'flex w-full items-center justify-between gap-2 rounded-md px-2 py-1.5 text-left transition-colors',
                'hover:bg-foreground/5 disabled:cursor-default disabled:opacity-60',
                isEnrolled && 'bg-success/5',
              )}
            >
              <div className="min-w-0 flex-1">
                <div className="text-foreground truncate text-xs font-medium">
                  {primaryLabel}
                </div>
                {secondaryLabel && (
                  <div className="text-foreground-alt/60 micro-ten truncate font-mono">
                    {secondaryLabel}
                  </div>
                )}
                <div className="text-foreground-alt/60 micro-ten">
                  {outcome ??
                    (member.roleId === 'org:owner' ? 'Owner' : 'Member')}
                </div>
              </div>
              <div className="shrink-0">
                {isEnrolled ? (
                  <LuCheck className="text-success size-3.5" />
                ) : isEnrolling ? (
                  <span className="text-foreground-alt text-xs">Adding…</span>
                ) : (
                  <LuUserPlus className="text-foreground-alt/50 size-3.5" />
                )}
              </div>
            </button>
          )
        })}
      </div>
      {enrollError && <p className="text-destructive text-xs">{enrollError}</p>}
    </>
  )
}
