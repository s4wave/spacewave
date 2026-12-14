import { useCallback, useEffect, useState } from 'react'
import { LuCheck, LuClipboard, LuTrash2 } from 'react-icons/lu'
import { DashboardButton } from '@s4wave/web/ui/DashboardButton.js'
import type { OrgInviteInfo } from '@s4wave/sdk/provider/spacewave/spacewave.pb.js'

import { OrgCardNotice } from './OrgCardNotice.js'
import { inviteUsesLabel, orgFailure } from './org-copy.js'

// OrgInviteSection renders the invite links as the rows of a SettingsCard,
// each with Copy and Revoke. The parent section's action creates a link.
export function OrgInviteSection(props: {
  invites: OrgInviteInfo[]
  onRevoke: (inviteId: string) => Promise<void>
}) {
  if (props.invites.length === 0) {
    return (
      <p className="text-foreground-alt px-3.5 py-3 text-xs">
        No invite links yet. Create one to share with people you want to add.
      </p>
    )
  }
  return (
    <>
      {props.invites.map((invite) => (
        <InviteRow key={invite.id} invite={invite} onRevoke={props.onRevoke} />
      ))}
    </>
  )
}

// InviteRow is one invite link: its code in full, which wraps rather than
// clips, and how often it was used, with Copy and Revoke at the right edge,
// or under the code in a narrow pane. A failed copy or revoke reads as a
// notice under the row.
function InviteRow(props: {
  invite: OrgInviteInfo
  onRevoke: (inviteId: string) => Promise<void>
}) {
  const { invite, onRevoke } = props
  const [copied, setCopied] = useState(false)
  const [revoking, setRevoking] = useState(false)
  const [error, setError] = useState('')

  useEffect(() => {
    if (!copied) return
    const id = setTimeout(() => setCopied(false), 2000)
    return () => clearTimeout(id)
  }, [copied])

  const handleCopy = useCallback(async () => {
    const token = invite.token ?? ''
    setError('')
    try {
      await navigator.clipboard.writeText(token)
      setCopied(true)
    } catch (err) {
      setError(orgFailure("Couldn't copy this invite link", err))
    }
  }, [invite.token])

  const handleRevoke = useCallback(async () => {
    if (revoking) return
    setRevoking(true)
    setError('')
    try {
      await onRevoke(invite.id ?? '')
    } catch (err) {
      setError(orgFailure("Couldn't revoke this invite link", err))
    } finally {
      setRevoking(false)
    }
  }, [onRevoke, invite.id, revoking])

  return (
    <>
      <div className="flex flex-wrap items-center justify-between gap-x-3 gap-y-2 px-3.5 py-3">
        <div className="min-w-0 flex-1 basis-40">
          <h3 className="text-foreground font-mono text-xs break-all select-all">
            {invite.token}
          </h3>
          <p className="text-foreground-alt/60 mt-0.5 text-xs">
            {inviteUsesLabel(invite.uses, invite.maxUses)}
          </p>
        </div>
        <div className="ml-auto flex shrink-0 gap-1.5">
          <DashboardButton
            icon={
              copied ? (
                <LuCheck aria-hidden className="size-3.5" />
              ) : (
                <LuClipboard aria-hidden className="size-3.5" />
              )
            }
            onClick={() => void handleCopy()}
            className="w-20 justify-center"
          >
            {copied ? 'Copied' : 'Copy'}
          </DashboardButton>
          <DashboardButton
            icon={<LuTrash2 aria-hidden className="size-3.5" />}
            onClick={() => void handleRevoke()}
            disabled={revoking}
            variant="destructive"
            className="w-24 justify-center"
          >
            {revoking ? 'Revoking…' : 'Revoke'}
          </DashboardButton>
        </div>
      </div>
      {error && (
        <OrgCardNotice testId="org-invite-row-error">{error}</OrgCardNotice>
      )}
    </>
  )
}
