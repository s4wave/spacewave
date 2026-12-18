import { useCallback, useState, type ReactNode } from 'react'
import { LuHouse, LuTrash2 } from 'react-icons/lu'

import { DashboardButton } from '@s4wave/web/ui/DashboardButton.js'
import {
  Dialog,
  DialogContent,
  DialogDescription,
  DialogFooter,
  DialogHeader,
  DialogTitle,
} from '@s4wave/web/ui/dialog.js'

// ObjectConfirmDialogProps are the props of ObjectConfirmDialog.
export interface ObjectConfirmDialogProps {
  // open shows the dialog; onOpenChange(false) asks the host to close it.
  open: boolean
  onOpenChange: (open: boolean) => void
  title: string
  description: ReactNode
  // confirmLabel names the write, and savingLabel shows while it runs.
  confirmLabel: string
  savingLabel: string
  icon: ReactNode
  destructive?: boolean
  // failure is the line shown when the write throws, stating the recovery.
  failure: string
  // onConfirm runs the write and resolves once the World holds it.
  onConfirm: () => Promise<void>
}

// ObjectConfirmDialog asks before one write on an object: Cancel, or the
// write named on its button. A write in flight disables both buttons; a
// failed write keeps the dialog open with the reason, and a saved one closes
// it. Object details and the object browser's row actions share it.
export function ObjectConfirmDialog({
  open,
  onOpenChange,
  title,
  description,
  confirmLabel,
  savingLabel,
  icon,
  destructive,
  failure,
  onConfirm,
}: ObjectConfirmDialogProps) {
  const [submitting, setSubmitting] = useState(false)
  const [error, setError] = useState<string>()

  const handleOpenChange = useCallback(
    (next: boolean) => {
      if (!next) {
        setError(undefined)
        setSubmitting(false)
      }
      onOpenChange(next)
    },
    [onOpenChange],
  )

  const handleConfirm = useCallback(async () => {
    setSubmitting(true)
    setError(undefined)
    try {
      await onConfirm()
      handleOpenChange(false)
    } catch (err) {
      console.error(`${title} failed`, err)
      setError(failure)
      setSubmitting(false)
    }
  }, [handleOpenChange, onConfirm, title, failure])

  return (
    <Dialog open={open} onOpenChange={handleOpenChange}>
      <DialogContent>
        <DialogHeader>
          <DialogTitle>{title}</DialogTitle>
          <DialogDescription>{description}</DialogDescription>
        </DialogHeader>

        {error && (
          <p role="alert" className="text-destructive text-xs">
            {error}
          </p>
        )}

        <DialogFooter>
          <DashboardButton
            icon={null}
            onClick={() => handleOpenChange(false)}
            disabled={submitting}
            className="justify-center"
          >
            Cancel
          </DashboardButton>
          <DashboardButton
            variant={destructive ? 'destructive' : 'primary'}
            icon={icon}
            onClick={() => void handleConfirm()}
            disabled={submitting}
            aria-busy={submitting}
            className="justify-center"
          >
            {submitting ? savingLabel : confirmLabel}
          </DashboardButton>
        </DialogFooter>
      </DialogContent>
    </Dialog>
  )
}

// ObjectWriteDialogProps are the props of the dialogs for one named write.
interface ObjectWriteDialogProps {
  objectKey: string
  open: boolean
  onOpenChange: (open: boolean) => void
  onConfirm: () => Promise<void>
}

// DeleteObjectDialog confirms deleting an object and all its data.
export function DeleteObjectDialog({
  objectKey,
  ...props
}: ObjectWriteDialogProps) {
  return (
    <ObjectConfirmDialog
      {...props}
      title="Delete object"
      description={
        <>
          This will permanently delete &ldquo;{objectKey}&rdquo; and all its
          data.
        </>
      }
      confirmLabel="Delete object"
      savingLabel="Deleting…"
      icon={<LuTrash2 aria-hidden className="size-3.5" />}
      destructive
      failure="Delete could not be completed. Try again."
    />
  )
}

// SetIndexDialog confirms making an object the one the Space opens to.
export function SetIndexDialog({
  objectKey,
  ...props
}: ObjectWriteDialogProps) {
  return (
    <ObjectConfirmDialog
      {...props}
      title="Set as index"
      description={
        <>
          The Space will open to &ldquo;{objectKey}&rdquo; instead of its
          current index.
        </>
      }
      confirmLabel="Set as index"
      savingLabel="Saving…"
      icon={<LuHouse aria-hidden className="size-3.5" />}
      failure="The index could not be changed. Try again."
    />
  )
}
