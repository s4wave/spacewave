import { useId, type ComponentProps, type ReactNode } from 'react'

import { cn } from '@s4wave/web/style/utils.js'

import { fieldClass, fieldLabelClass } from './field-classes.js'

export interface FieldProps extends Omit<ComponentProps<'input'>, 'id'> {
  label: string
  // error says why the value cannot be used. It takes the hint's place.
  error?: ReactNode
  // hint is one line the reader needs before or after filling the field.
  hint?: ReactNode
  // action is the button that uses the value, on the input's row.
  action?: ReactNode
  // variant sets the value's type: mono for links and addresses, code for a
  // short code a person reads out.
  variant?: 'text' | 'mono' | 'code'
}

const valueType = {
  text: '',
  mono: 'font-mono',
  code: 'font-mono text-base tracking-widest',
} as const

/**
 * Field is a labelled one-line input: the label above it, the button that uses
 * its value beside it, and one line below it for a hint or an error. className
 * lays out the whole field.
 */
export function Field({
  label,
  error,
  hint,
  action,
  variant = 'text',
  className,
  ...input
}: FieldProps) {
  const id = useId()
  const note = error || hint
  return (
    <div className={cn('min-w-0', className)}>
      <label htmlFor={id} className={fieldLabelClass}>
        {label}
      </label>
      <div className="flex gap-2">
        <input
          id={id}
          aria-invalid={!!error}
          aria-describedby={note ? `${id}-note` : undefined}
          className={cn(fieldClass, valueType[variant])}
          {...input}
        />
        {action}
      </div>
      {note && (
        <p
          id={`${id}-note`}
          role={error ? 'alert' : undefined}
          className={cn(
            'mt-1.5 text-xs leading-relaxed text-pretty break-words',
            error ? 'text-destructive' : 'text-foreground-alt/70',
          )}
        >
          {note}
        </p>
      )}
    </div>
  )
}
