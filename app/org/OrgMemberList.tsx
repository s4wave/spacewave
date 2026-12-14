import { useCallback, useState } from 'react'
import { LuUserMinus } from 'react-icons/lu'
import { DashboardButton } from '@s4wave/web/ui/DashboardButton.js'
import type { OrgMemberInfo } from '@s4wave/sdk/provider/spacewave/spacewave.pb.js'
import { ORG_ROLE_OWNER } from './org-constants.js'
import { OrgCardNotice } from './OrgCardNotice.js'
import { orgFailure } from './org-copy.js'

function getOrgMemberPrimaryLabel(member: OrgMemberInfo): string {
  return member.entityId || member.subjectId || 'Unknown member'
}

function getOrgMemberSecondaryLabel(member: OrgMemberInfo): string {
  if (member.entityId && member.subjectId) return member.subjectId
  return ''
}

// OrgMemberList renders the org members as the rows of a SettingsCard, each
// with its username, role and join date, its account ID, and for owners a
// Remove press on every member who is not an owner.
export function OrgMemberList(props: {
  members: OrgMemberInfo[]
  isOwner: boolean
  onRemove?: (memberId: string) => Promise<void>
}) {
  if (props.members.length === 0) {
    return (
      <p
        className="text-foreground-alt px-3.5 py-3 text-xs"
        data-testid="org-members-empty"
      >
        No members yet.
      </p>
    )
  }

  return (
    <>
      {props.members.map((member) => (
        <OrgMemberRow
          key={member.id}
          member={member}
          isOwner={props.isOwner}
          onRemove={props.onRemove}
        />
      ))}
    </>
  )
}

// OrgMemberRow is one member: the name and role over the full account ID,
// which wraps rather than clips, with Remove at the right edge, or under the
// text in a narrow pane. A failed removal reads as a notice under the row.
function OrgMemberRow(props: {
  member: OrgMemberInfo
  isOwner: boolean
  onRemove?: (memberId: string) => Promise<void>
}) {
  const { member, isOwner, onRemove } = props
  const [removing, setRemoving] = useState(false)
  const [error, setError] = useState('')
  const isMemberOwner = member.roleId === ORG_ROLE_OWNER
  const roleLabel = isMemberOwner ? 'Owner' : 'Member'
  const joinedDate = member.createdAt
    ? new Date(Number(member.createdAt)).toLocaleDateString()
    : ''
  const name = getOrgMemberPrimaryLabel(member)
  const accountId = getOrgMemberSecondaryLabel(member)
  const canRemove = isOwner && !isMemberOwner && !!onRemove

  const handleRemove = useCallback(async () => {
    if (!onRemove || removing) return
    setRemoving(true)
    setError('')
    try {
      await onRemove(member.subjectId ?? '')
    } catch (err) {
      setError(orgFailure(`Couldn't remove ${name}`, err))
    } finally {
      setRemoving(false)
    }
  }, [onRemove, removing, member.subjectId, name])

  return (
    <>
      <div className="flex flex-wrap items-center justify-between gap-x-3 gap-y-2 px-3.5 py-3">
        <div className="min-w-0 flex-1 basis-40">
          <h3 className="text-foreground text-xs font-medium break-words">
            {name}
          </h3>
          <p className="text-foreground-alt/60 mt-0.5 text-xs">
            {joinedDate ? `${roleLabel} · Joined ${joinedDate}` : roleLabel}
          </p>
          {accountId && (
            <p className="text-foreground-alt/60 font-mono text-xs break-all select-all">
              {accountId}
            </p>
          )}
        </div>
        {canRemove && (
          <div className="ml-auto flex w-24 shrink-0 justify-end">
            <DashboardButton
              icon={<LuUserMinus aria-hidden className="size-3.5" />}
              onClick={() => void handleRemove()}
              disabled={removing}
              variant="destructive"
              className="w-full justify-center"
            >
              {removing ? 'Removing…' : 'Remove'}
            </DashboardButton>
          </div>
        )}
      </div>
      {error && (
        <OrgCardNotice testId="org-member-remove-error">{error}</OrgCardNotice>
      )}
    </>
  )
}
