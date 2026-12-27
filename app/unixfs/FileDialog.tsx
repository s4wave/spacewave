import type { ComponentProps, ReactNode } from 'react'

import {
  Dialog,
  DialogContent,
  DialogDescription,
  DialogFooter,
  DialogHeader,
  DialogTitle,
} from '@s4wave/web/ui/dialog.js'

/**
 * FileDialog is the frame of the file browser's questions: the question, what
 * it means, any fields, and the answers in one row at its foot with the
 * likeliest last. A dialog with no onClose stays until it is answered.
 */
export function FileDialog({
  title,
  description,
  status,
  actions,
  onClose,
  className,
  children,
}: {
  title: string
  description: ComponentProps<typeof DialogDescription>
  // status is the line beside the answers, such as the chosen folder.
  status?: ReactNode
  actions: ReactNode
  onClose?: () => void
  className?: string
  children?: ReactNode
}) {
  // stay keeps an unanswered question open.
  const stay = onClose ? undefined : (event: Event) => event.preventDefault()
  return (
    <Dialog open onOpenChange={(open) => !open && onClose?.()}>
      <DialogContent
        showCloseButton={false}
        className={className}
        onEscapeKeyDown={stay}
        onInteractOutside={stay}
      >
        <DialogHeader className="min-w-0 text-left">
          <DialogTitle variant="wrapping">{title}</DialogTitle>
          <DialogDescription {...description} />
        </DialogHeader>
        {children}
        <DialogFooter className="min-w-0 flex-row flex-wrap items-center justify-end pointer-coarse:[&_button]:h-11">
          {status}
          {actions}
        </DialogFooter>
      </DialogContent>
    </Dialog>
  )
}
