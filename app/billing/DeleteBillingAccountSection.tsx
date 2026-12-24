import { useCallback, useId, useState } from 'react'
import { LuTrash2, LuTriangleAlert } from 'react-icons/lu'

import { SessionContext } from '@s4wave/web/contexts/resource-contexts.js'
import {
  ViewerNotice,
  ViewerSectionHeading,
} from '@s4wave/web/object/ViewerNotice.js'
import { cn } from '@s4wave/web/style/utils.js'
import { DashboardButton } from '@s4wave/web/ui/DashboardButton.js'
import {
  Dialog,
  DialogContent,
  DialogDescription,
  DialogFooter,
  DialogHeader,
  DialogTitle,
} from '@s4wave/web/ui/dialog.js'
import { BillingStatus } from '@s4wave/sdk/provider/spacewave/spacewave.pb.js'
import {
  deleteBillingAccountDisabledReason,
  pressFailureText,
} from './billing-utils.js'

// DeleteBillingAccountSectionProps are the props of a
// DeleteBillingAccountSection.
export interface DeleteBillingAccountSectionProps {
  billingAccountId: string
  displayName: string
  status?: BillingStatus
  assigneeCount: number
  disabledReasonOverride?: string | null
  onDeleted: () => void
}

// DeleteBillingAccountSection renders the billing account's delete action and
// its confirmation dialog. While the account cannot be deleted yet, the reason
// shows under the disabled press, where touch and narrow panes can read it.
export function DeleteBillingAccountSection({
  billingAccountId,
  displayName,
  status,
  assigneeCount,
  disabledReasonOverride,
  onDeleted,
}: DeleteBillingAccountSectionProps) {
  const session = SessionContext.useContext().value
  const [open, setOpen] = useState(false)
  const [confirmText, setConfirmText] = useState('')
  const [deleting, setDeleting] = useState(false)
  const [error, setError] = useState<string | null>(null)
  const confirmInputId = useId()
  const reasonId = useId()

  const disabledReason =
    disabledReasonOverride ??
    deleteBillingAccountDisabledReason(status, assigneeCount)
  const deleteDisabled = !session || deleting || !!disabledReason
  const confirmed = confirmText.trim() === 'DELETE'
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
      setOpen(next)
    },
    [deleting],
  )

  const handleDelete = useCallback(async () => {
    if (!session || !billingAccountId || deleting || !confirmed) return
    setDeleting(true)
    setError(null)
    try {
      await session.spacewave.deleteBillingAccount(billingAccountId)
      handleOpenChange(false)
      onDeleted()
    } catch (err) {
      setError(err instanceof Error ? err.message : String(err))
      setDeleting(false)
    }
  }, [
    session,
    billingAccountId,
    deleting,
    confirmed,
    handleOpenChange,
    onDeleted,
  ])

  return (
    <section className="space-y-2">
      <ViewerSectionHeading icon={<LuTriangleAlert />} inset="none">
        Danger zone
      </ViewerSectionHeading>
      <div className="flex flex-wrap items-center gap-2">
        <DashboardButton
          icon={<LuTrash2 className="size-3" />}
          onClick={() => handleOpenChange(true)}
          disabled={deleteDisabled}
          variant="destructive"
          aria-describedby={disabledReason ? reasonId : undefined}
        >
          Delete billing account
        </DashboardButton>
      </div>
      {disabledReason ? (
        <p
          id={reasonId}
          data-testid="delete-billing-account-reason"
          className="text-foreground-alt/70 text-xs leading-relaxed"
        >
          {disabledReason}
        </p>
      ) : null}
      <p className="text-foreground-alt/60 text-xs leading-relaxed">
        Deleting removes this billing account for good. You can delete it once
        its subscription is canceled and no account or organization uses it.
      </p>
      <Dialog open={open} onOpenChange={handleOpenChange}>
        <DialogContent>
          <DialogHeader>
            <DialogTitle>Delete billing account?</DialogTitle>
            <DialogDescription>
              This permanently deletes{' '}
              <span className="text-foreground font-medium break-words">
                {displayName || 'this billing account'}
              </span>
              . This can't be undone, and no account or organization can use it
              again.
            </DialogDescription>
          </DialogHeader>
          <div>
            <label
              htmlFor={confirmInputId}
              className="text-foreground-alt mb-1.5 block text-xs select-none"
            >
              Type <span className="text-destructive font-medium">DELETE</span>{' '}
              to confirm.
            </label>
            <input
              id={confirmInputId}
              ref={handleConfirmInputRef}
              type="text"
              value={confirmText}
              onChange={(e) => setConfirmText(e.target.value)}
              placeholder="DELETE"
              className={cn(
                'border-foreground/20 bg-background/30 text-foreground placeholder:text-foreground-alt/60 w-full rounded-md border px-3 py-2 text-sm transition-colors outline-none',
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
          {error && (
            <ViewerNotice
              testId="delete-billing-account-error"
              role="alert"
              tone="alert"
            >
              {pressFailureText("Couldn't delete the billing account.", error)}
            </ViewerNotice>
          )}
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
              {deleting ? 'Deleting…' : 'Delete billing account'}
            </button>
          </DialogFooter>
        </DialogContent>
      </Dialog>
    </section>
  )
}
