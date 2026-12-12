import { useCallback, useId, useState } from 'react'
import { LuTrash2 } from 'react-icons/lu'

import { cn } from '@s4wave/web/style/utils.js'
import { DashboardButton } from '@s4wave/web/ui/DashboardButton.js'
import {
  SettingsCard,
  SettingsRow,
  SettingsSection,
} from '@s4wave/web/ui/SettingsSection.js'
import {
  SessionContext,
  useSessionNavigate,
} from '@s4wave/web/contexts/resource-contexts.js'
import {
  Dialog,
  DialogContent,
  DialogDescription,
  DialogFooter,
  DialogHeader,
  DialogTitle,
} from '@s4wave/web/ui/dialog.js'

export interface OrgActionsSectionProps {
  orgId: string
  displayName: string
  spaceCount: number
}

// OrgActionsSection is the owner's Delete section of the Organization
// Inspector. Delete stays disabled, and its row says why, while the
// organization still owns spaces.
export function OrgActionsSection({
  orgId,
  displayName,
  spaceCount,
}: OrgActionsSectionProps) {
  const [dialogOpen, setDialogOpen] = useState(false)
  const blocked = spaceCount > 0

  return (
    <SettingsSection title="Delete">
      <SettingsCard>
        <SettingsRow
          title="Delete organization"
          description={
            blocked
              ? `Remove or transfer its ${spaceCount} space${spaceCount !== 1 ? 's' : ''} first.`
              : 'This cannot be undone.'
          }
          action={
            <DashboardButton
              variant="destructive"
              icon={<LuTrash2 aria-hidden className="size-3.5" />}
              onClick={() => setDialogOpen(true)}
              disabled={blocked}
              className="w-full justify-center"
            >
              Delete…
            </DashboardButton>
          }
        />
      </SettingsCard>

      <DeleteOrgDialog
        open={dialogOpen}
        onOpenChange={setDialogOpen}
        orgId={orgId}
        displayName={displayName}
      />
    </SettingsSection>
  )
}

interface DeleteOrgDialogProps {
  open: boolean
  onOpenChange: (open: boolean) => void
  orgId: string
  displayName: string
}

// DeleteOrgDialog confirms deletion by asking the owner to type the
// organization name.
function DeleteOrgDialog({
  open,
  onOpenChange,
  orgId,
  displayName,
}: DeleteOrgDialogProps) {
  const session = SessionContext.useContext().value
  const navigateSession = useSessionNavigate()
  const [confirmText, setConfirmText] = useState('')
  const [deleting, setDeleting] = useState(false)
  const [error, setError] = useState<string | null>(null)
  const confirmInputId = useId()

  const confirmed =
    confirmText.trim().toLowerCase() === displayName.trim().toLowerCase()
  const handleConfirmInputRef = useCallback((node: HTMLInputElement | null) => {
    node?.focus()
  }, [])

  const handleOpenChange = useCallback(
    (next: boolean) => {
      if (deleting) return
      if (!next) {
        setConfirmText('')
        setError(null)
      }
      onOpenChange(next)
    },
    [deleting, onOpenChange],
  )

  const handleDelete = useCallback(async () => {
    if (!session || !confirmed || deleting) return
    setDeleting(true)
    setError(null)
    try {
      await session.spacewave.deleteOrganization(orgId)
      navigateSession({ path: '' })
    } catch (err) {
      setError(err instanceof Error ? err.message : 'Failed to delete')
      setDeleting(false)
    }
  }, [session, orgId, confirmed, deleting, navigateSession])

  return (
    <Dialog open={open} onOpenChange={handleOpenChange}>
      <DialogContent>
        <DialogHeader>
          <DialogTitle>Delete Organization</DialogTitle>
          <DialogDescription>
            This will permanently delete the organization and cannot be undone.
          </DialogDescription>
        </DialogHeader>
        <div>
          <label
            htmlFor={confirmInputId}
            className="text-foreground-alt mb-1.5 block text-xs select-none"
          >
            Type{' '}
            <span className="text-foreground font-medium">{displayName}</span>{' '}
            to confirm.
          </label>
          <input
            id={confirmInputId}
            ref={handleConfirmInputRef}
            type="text"
            value={confirmText}
            onChange={(e) => setConfirmText(e.target.value)}
            placeholder={displayName}
            className={cn(
              'border-foreground/20 bg-background/30 text-foreground placeholder:text-foreground-alt/50 w-full rounded-md border px-3 py-2 text-sm transition-colors outline-none',
              'focus:border-destructive/50',
            )}
            onKeyDown={(e) => {
              if (e.nativeEvent.isComposing) return
              if (e.key === 'Enter' && confirmed && !deleting) {
                void handleDelete()
              }
            }}
          />
        </div>
        {error && <p className="text-destructive text-xs">{error}</p>}
        <DialogFooter>
          <button
            type="button"
            onClick={() => handleOpenChange(false)}
            disabled={deleting}
            className="text-foreground-alt hover:text-foreground rounded-md px-4 py-2 text-sm transition-colors disabled:cursor-not-allowed disabled:opacity-50"
          >
            Cancel
          </button>
          <button
            type="button"
            onClick={() => void handleDelete()}
            disabled={!confirmed || deleting}
            className={cn(
              'rounded-md border px-4 py-2 text-sm transition-all',
              'border-destructive bg-destructive/20 text-destructive hover:bg-destructive/30',
              'disabled:cursor-not-allowed disabled:opacity-50',
            )}
          >
            {deleting ? 'Deleting…' : 'Delete Organization'}
          </button>
        </DialogFooter>
      </DialogContent>
    </Dialog>
  )
}
