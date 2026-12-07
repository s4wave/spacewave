import { useId, type ComponentProps, type ReactNode, type Ref } from 'react'

import { cn } from '@s4wave/web/style/utils.js'

import { wizardTextareaClassName } from './wizard-field-styles.js'
import { WizardFieldFrame } from './WizardFieldFrame.js'

export interface WizardTextareaFieldProps extends ComponentProps<'textarea'> {
  label: ReactNode
  help?: ReactNode
  // error marks the value invalid and says why, in place of help.
  error?: string
  fieldClassName?: string
  labelClassName?: string
  textareaRef?: Ref<HTMLTextAreaElement>
}

/** WizardTextareaField is a labeled multi-line input with its help or error line. */
export function WizardTextareaField({
  label,
  help,
  error,
  fieldClassName,
  labelClassName,
  className,
  textareaRef,
  ...props
}: WizardTextareaFieldProps) {
  const noteId = useId()
  return (
    <WizardFieldFrame
      label={label}
      help={help}
      error={error}
      noteId={noteId}
      fieldClassName={fieldClassName}
      labelClassName={labelClassName}
    >
      <textarea
        ref={textareaRef}
        className={cn(
          wizardTextareaClassName,
          error && 'border-destructive/60',
          className,
        )}
        aria-invalid={error ? true : undefined}
        aria-describedby={error || help ? noteId : undefined}
        {...props}
      />
    </WizardFieldFrame>
  )
}
