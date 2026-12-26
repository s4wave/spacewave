import { useCallback, useId, useRef, type FormEvent } from 'react'
import { LuCheck, LuCopy } from 'react-icons/lu'

import type { OrgMemberInfo } from '@s4wave/sdk/provider/spacewave/spacewave.pb.js'
import type { Session } from '@s4wave/sdk/session/session.js'
import { useResourceValue } from '@aptre/bldr-sdk/hooks/useResource.js'
import { SessionContext } from '@s4wave/web/contexts/resource-contexts.js'
import { SpaceContainerContext } from '@s4wave/web/contexts/space-container-context.js'
import { CardButton } from '@s4wave/web/ui/CardButton.js'
import { Field } from '@s4wave/web/ui/Field.js'
import {
  Dialog,
  DialogContent,
  DialogHeader,
  DialogTitle,
} from '@s4wave/web/ui/dialog.js'
import { fieldClass, fieldLabelClass } from '@s4wave/web/ui/field-classes.js'
import { SegmentedControl } from '@s4wave/web/ui/SegmentedControl.js'
import {
  Tabs,
  TabsContent,
  TabsList,
  TabsTrigger,
} from '@s4wave/web/ui/tabs.js'

import { InviteOrgMembers } from './InviteOrgMembers.js'
import {
  expiryOptions,
  inviteRoles,
  useInviteFlow,
  type InviteFlow,
  type InviteRole,
} from './invite-flow.js'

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

/** InviteLimitFields edits how often and how long a new code or link works. */
function InviteLimitFields({ flow }: { flow: InviteFlow }) {
  const expiresId = useId()

  return (
    <div className="grid grid-cols-2 gap-3">
      <Field
        label="Max uses"
        inputMode="numeric"
        value={flow.limits.maxUses}
        onChange={(e) => flow.setLimits({ maxUses: e.target.value })}
        placeholder="No limit"
        disabled={flow.creating}
        error={
          flow.maxUses === null && 'Use a whole number, or leave it empty.'
        }
      />
      <div className="min-w-0">
        <label htmlFor={expiresId} className={fieldLabelClass}>
          Expires after
        </label>
        <select
          id={expiresId}
          value={flow.limits.expiresInHours}
          onChange={(e) =>
            flow.setLimits({ expiresInHours: Number(e.target.value) })
          }
          disabled={flow.creating}
          className={fieldClass}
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

/** inviteTerms says who can use a created invite, for what and how long. */
function inviteTerms(flow: InviteFlow): string {
  // Name how many people can join.
  const uses = flow.maxUses ?? 0
  let who = `Up to ${uses} people`
  if (uses === 0) who = 'Anyone'
  if (uses === 1) who = 'One person'

  // Name when it stops working.
  const { expiresInHours } = flow.limits
  const expiry = expiryOptions.find(({ hours }) => hours === expiresInHours)
  const verb = flow.role === 'reader' ? 'view' : 'edit'
  return expiresInHours
    ? `${who} can use it to ${verb}, for ${expiry?.label}. Remove it sooner in Members.`
    : `${who} can use it to ${verb}, until you remove it in Members.`
}

/** InviteResult shows a created code or link with its copy button and terms. */
function InviteResult({
  flow,
  label,
  value,
  variant,
}: {
  flow: InviteFlow
  label: string
  value: string
  variant: 'mono' | 'code'
}) {
  const inputRef = useRef<HTMLInputElement>(null)

  return (
    <Field
      ref={inputRef}
      label={label}
      variant={variant}
      readOnly
      value={value}
      onFocus={(e) => e.target.select()}
      hint={inviteTerms(flow)}
      action={
        <CardButton
          size="page"
          rank="primary"
          icon={flow.copied ? <LuCheck aria-hidden /> : <LuCopy aria-hidden />}
          label={flow.copied ? 'Copied' : 'Copy'}
          aria-label={flow.copied ? 'Copied' : `Copy ${label.toLowerCase()}`}
          className="w-28"
          onClick={() => void flow.copy(value, inputRef.current)}
        />
      }
    />
  )
}

/** CreateInviteButton makes an invite with the chosen access and limits. */
function CreateInviteButton({
  flow,
  label,
}: {
  flow: InviteFlow
  label: string
}) {
  return (
    <CardButton
      size="page"
      rank="primary"
      label={flow.creating ? 'Creating…' : label}
      disabled={!flow.canCreate}
      className="w-full"
      onClick={() => void flow.createInvite()}
    />
  )
}

/** InviteCodeTab makes a short code to read out or type. */
function InviteCodeTab({ flow }: { flow: InviteFlow }) {
  return (
    <div className="space-y-4">
      <InviteLimitFields flow={flow} />
      {flow.shortCode ? (
        <InviteResult
          flow={flow}
          label="Invite code"
          value={flow.shortCode}
          variant="code"
        />
      ) : flow.inviteResp ? (
        <p role="alert" className="text-foreground-alt text-xs">
          No code is available right now. Use a link instead.
        </p>
      ) : (
        <CreateInviteButton flow={flow} label="Create code" />
      )}
    </div>
  )
}

/** InviteLinkTab makes a link to send. */
function InviteLinkTab({ flow }: { flow: InviteFlow }) {
  return (
    <div className="space-y-4">
      <InviteLimitFields flow={flow} />
      {flow.inviteResp?.inviteMessage ? (
        <InviteResult
          flow={flow}
          label="Invite link"
          value={flow.inviteLink}
          variant="mono"
        />
      ) : (
        <CreateInviteButton flow={flow} label="Create link" />
      )}
    </div>
  )
}

/** InviteUsernameTab sends an invite to one Spacewave account. */
function InviteUsernameTab({ flow }: { flow: InviteFlow }) {
  const canSend =
    flow.hasSession &&
    !flow.creating &&
    !flow.usernameSent &&
    !!flow.username.trim()
  const handleSubmit = (event: FormEvent) => {
    event.preventDefault()
    if (canSend) void flow.sendUsernameInvite()
  }
  return (
    <form onSubmit={handleSubmit}>
      <Field
        label="Spacewave username"
        autoComplete="off"
        autoCapitalize="none"
        spellCheck={false}
        value={flow.username}
        onChange={(e) => flow.setUsername(e.target.value)}
        disabled={flow.creating}
        action={
          <CardButton
            type="submit"
            size="page"
            rank="primary"
            icon={flow.usernameSent ? <LuCheck aria-hidden /> : undefined}
            label={
              flow.usernameSent ? 'Sent' : flow.creating ? 'Sending…' : 'Send'
            }
            disabled={!canSend}
            className="w-28"
          />
        }
      />
    </form>
  )
}

export interface InviteFormProps {
  flow: InviteFlow
  session: Session | null
  spaceId: string
  isCloudProvider: boolean
  org: ReturnType<typeof useOrgMemberSource>
}

// InviteForm is the body of the invite dialog: how to invite, the access the
// person gets, and the chosen way's own controls.
export function InviteForm({
  flow,
  session,
  spaceId,
  isCloudProvider,
  org,
}: InviteFormProps) {
  const defaultTab = org.hasOrgTab
    ? 'members'
    : isCloudProvider
      ? 'username'
      : 'link'
  return (
    <Tabs defaultValue={defaultTab} key={defaultTab} className="min-w-0">
      {(org.hasOrgTab || isCloudProvider) && (
        <TabsList>
          {org.hasOrgTab && (
            <TabsTrigger variant="compact" value="members">
              Org members
            </TabsTrigger>
          )}
          {isCloudProvider && (
            <>
              <TabsTrigger variant="compact" value="username">
                Username
              </TabsTrigger>
              <TabsTrigger variant="compact" value="code">
                Code
              </TabsTrigger>
            </>
          )}
          <TabsTrigger variant="compact" value="link">
            Link
          </TabsTrigger>
        </TabsList>
      )}

      <div className="my-2 flex items-center justify-between gap-3">
        <span
          aria-hidden
          className="text-foreground-alt text-xs font-medium select-none"
        >
          Access
        </span>
        <SegmentedControl<InviteRole>
          label="Access"
          options={inviteRoles}
          value={flow.role}
          onChange={flow.setRole}
          disabled={flow.creating}
          className="w-48"
        />
      </div>

      {org.hasOrgTab && (
        <TabsContent value="members">
          <InviteOrgMembers
            session={session}
            spaceId={spaceId}
            members={org.members}
            loading={org.loading}
            role={flow.role}
          />
        </TabsContent>
      )}
      {isCloudProvider && (
        <>
          <TabsContent value="username">
            <InviteUsernameTab flow={flow} />
          </TabsContent>
          <TabsContent value="code">
            <InviteCodeTab flow={flow} />
          </TabsContent>
        </>
      )}
      <TabsContent value="link">
        <InviteLinkTab flow={flow} />
      </TabsContent>

      {flow.error && (
        <p role="alert" className="text-destructive text-xs break-words">
          {flow.error}
        </p>
      )}
    </Tabs>
  )
}

// AddUserDialog invites people to a Space.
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
  const org = useOrgMemberSource(orgId, orgMembers, orgMembersLoading)
  const { reset } = flow

  const handleOpenChange = useCallback(
    (next: boolean) => {
      if (!next) reset()
      onOpenChange(next)
    },
    [onOpenChange, reset],
  )

  return (
    <Dialog open={open} onOpenChange={handleOpenChange}>
      <DialogContent aria-describedby={undefined}>
        <DialogHeader className="mr-6 min-w-0 text-left">
          <DialogTitle variant="wrapping">
            Invite people to {spaceName}
          </DialogTitle>
        </DialogHeader>
        <InviteForm
          flow={flow}
          session={session ?? null}
          spaceId={spaceId}
          isCloudProvider={isCloudProvider}
          org={org}
        />
      </DialogContent>
    </Dialog>
  )
}
