import { LuUnlink } from 'react-icons/lu'

import {
  Dialog,
  DialogContent,
  DialogDescription,
  DialogFooter,
  DialogHeader,
  DialogTitle,
} from '@s4wave/web/ui/dialog.js'

import type { AssignmentTarget } from './useBillingAssignments.js'

export interface DetachAssignmentDialogProps {
  target: AssignmentTarget | null
  busy: boolean
  onCancel: () => void
  onConfirm: () => void
}

// DetachAssignmentDialog asks the person to confirm that an account or
// organization loses its billing account.
export function DetachAssignmentDialog({
  target,
  busy,
  onCancel,
  onConfirm,
}: DetachAssignmentDialogProps) {
  return (
    <Dialog
      open={target !== null}
      onOpenChange={(open) => {
        if (!open) onCancel()
      }}
    >
      <DialogContent>
        <DialogHeader>
          <DialogTitle>Detach billing from {target?.label}?</DialogTitle>
          <DialogDescription>
            The billing account assigned to{' '}
            <span className="text-foreground font-medium">{target?.label}</span>{' '}
            will be cleared. Anything it owns loses billing coverage and may be
            limited until you assign a billing account again.
          </DialogDescription>
        </DialogHeader>
        <DialogFooter>
          <button
            type="button"
            onClick={onCancel}
            disabled={busy}
            className="text-foreground-alt hover:text-foreground cursor-pointer rounded px-3 py-1.5 text-xs transition-colors disabled:cursor-not-allowed disabled:opacity-50"
          >
            Cancel
          </button>
          <button
            type="button"
            onClick={onConfirm}
            disabled={busy}
            className="border-destructive/30 bg-destructive/10 hover:bg-destructive/20 text-destructive flex cursor-pointer items-center gap-1 rounded-md border px-3 py-1.5 text-xs font-medium transition-colors disabled:cursor-not-allowed disabled:opacity-50"
          >
            <LuUnlink className="size-3" />
            <span>{busy ? 'Detaching…' : 'Detach'}</span>
          </button>
        </DialogFooter>
      </DialogContent>
    </Dialog>
  )
}
