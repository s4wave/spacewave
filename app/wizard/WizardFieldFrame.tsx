import { type ReactNode } from 'react'

import { cn } from '@s4wave/web/style/utils.js'

export interface WizardFieldFrameProps {
  label: ReactNode
  // help explains the field below its control. error replaces it while the
  // value cannot be used.
  help?: ReactNode
  error?: ReactNode
  // noteId identifies the help or error line, for the control's
  // aria-describedby.
  noteId?: string
  fieldClassName?: string
  labelClassName?: string
  children: ReactNode
}

/**
 * WizardFieldFrame lays out one wizard field: its label over its control,
 * then a help or error line. The note sits outside the label so it does not
 * become part of the control's name; noteId lets the control point at it.
 */
export function WizardFieldFrame({
  label,
  help,
  error,
  noteId,
  fieldClassName,
  labelClassName,
  children,
}: WizardFieldFrameProps) {
  const note = error || help
  return (
    <div className={cn('flex min-w-0 flex-col gap-2', fieldClassName)}>
      <label className="flex min-w-0 flex-col gap-2">
        <span
          className={cn(
            'text-foreground text-xs font-medium select-none',
            labelClassName,
          )}
        >
          {label}
        </span>
        {children}
      </label>
      {note && (
        <p
          id={noteId}
          className={cn(
            'text-xs leading-relaxed',
            error ? 'text-destructive' : 'text-foreground-alt',
          )}
        >
          {note}
        </p>
      )}
    </div>
  )
}
