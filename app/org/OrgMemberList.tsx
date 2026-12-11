import { useCallback, useState } from 'react'
import { LuUserMinus } from 'react-icons/lu'
import { DashboardButton } from '@s4wave/web/ui/DashboardButton.js'
import type { OrgMemberInfo } from '@s4wave/sdk/provider/spacewave/spacewave.pb.js'
import { ORG_ROLE_OWNER } from './org-constants.js'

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
        No members yet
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

function OrgMemberRow(props: {
  member: OrgMemberInfo
  isOwner: boolean
  onRemove?: (memberId: string) => Promise<void>
}) {
  const { member, isOwner, onRemove } = props
  const [removing, setRemoving] = useState(false)
  const isMemberOwner = member.roleId === ORG_ROLE_OWNER
  const roleLabel = isMemberOwner ? 'Owner' : 'Member'
  const joinedDate = member.createdAt
    ? new Date(Number(member.createdAt)).toLocaleDateString()
    : ''
  const accountId = getOrgMemberSecondaryLabel(member)
  const canRemove = isOwner && !isMemberOwner && !!onRemove

  const handleRemove = useCallback(async () => {
    if (!onRemove || removing) return
    setRemoving(true)
    try {
      await onRemove(member.subjectId ?? '')
    } finally {
      setRemoving(false)
    }
  }, [onRemove, removing, member.subjectId])

  return (
    <div className="flex items-center justify-between gap-3 px-3.5 py-3">
      <div className="min-w-0">
        <h3 className="text-foreground truncate text-xs font-medium">
          {getOrgMemberPrimaryLabel(member)}
        </h3>
        <p className="text-foreground-alt/60 mt-0.5 truncate text-xs">
          {joinedDate ? `${roleLabel} · Joined ${joinedDate}` : roleLabel}
        </p>
        {accountId && (
          <p className="text-foreground-alt/60 truncate font-mono text-xs select-all">
            {accountId}
          </p>
        )}
      </div>
      {canRemove && (
        <div className="flex w-24 shrink-0 justify-end">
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
  )
}
