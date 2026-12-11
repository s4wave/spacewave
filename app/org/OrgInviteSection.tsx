import { useCallback, useEffect, useState } from 'react'
import { LuCheck, LuClipboard, LuTrash2 } from 'react-icons/lu'
import { DashboardButton } from '@s4wave/web/ui/DashboardButton.js'
import type { OrgInviteInfo } from '@s4wave/sdk/provider/spacewave/spacewave.pb.js'

// OrgInviteSection renders the invite links as the rows of a SettingsCard,
// each with Copy and Revoke. The parent section's action creates a link.
export function OrgInviteSection(props: {
  invites: OrgInviteInfo[]
  onRevoke: (inviteId: string) => Promise<void>
}) {
  if (props.invites.length === 0) {
    return (
      <p className="text-foreground-alt px-3.5 py-3 text-xs">
        No invite links yet.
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

function InviteRow(props: {
  invite: OrgInviteInfo
  onRevoke: (inviteId: string) => Promise<void>
}) {
  const { invite, onRevoke } = props
  const [copied, setCopied] = useState(false)
  const [revoking, setRevoking] = useState(false)

  useEffect(() => {
    if (!copied) return
    const id = setTimeout(() => setCopied(false), 2000)
    return () => clearTimeout(id)
  }, [copied])

  const handleCopy = useCallback(async () => {
    const token = invite.token ?? ''
    await navigator.clipboard.writeText(token)
    setCopied(true)
  }, [invite.token])

  const handleRevoke = useCallback(async () => {
    if (revoking) return
    setRevoking(true)
    try {
      await onRevoke(invite.id ?? '')
    } finally {
      setRevoking(false)
    }
  }, [onRevoke, invite.id, revoking])

  const usesLabel = invite.maxUses
    ? `${invite.uses ?? 0} of ${invite.maxUses} uses`
    : `${invite.uses ?? 0} uses`

  return (
    <div className="flex items-center justify-between gap-3 px-3.5 py-3">
      <div className="min-w-0">
        <h3 className="text-foreground truncate font-mono text-xs select-all">
          {invite.token}
        </h3>
        <p className="text-foreground-alt/60 mt-0.5 truncate text-xs">
          {usesLabel}
        </p>
      </div>
      <div className="flex shrink-0 gap-1.5">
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
          Revoke
        </DashboardButton>
      </div>
    </div>
  )
}
