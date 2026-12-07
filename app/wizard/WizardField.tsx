import { useId, type ComponentProps, type ReactNode, type Ref } from 'react'

import { Input } from '@s4wave/web/ui/input.js'

import { WizardFieldFrame } from './WizardFieldFrame.js'

export interface WizardFieldProps extends ComponentProps<'input'> {
  label: ReactNode
  help?: ReactNode
  // error marks the value invalid and says why, in place of help.
  error?: string
  fieldClassName?: string
  labelClassName?: string
  inputRef?: Ref<HTMLInputElement>
  mono?: boolean
}

/** WizardField is a labeled text input with its help or error line. */
export function WizardField({
  label,
  help,
  error,
  fieldClassName,
  labelClassName,
  className: _className,
  inputRef,
  mono = false,
  ...props
}: WizardFieldProps) {
  const noteId = useId()
  const hasNote = !!(error || help)
  return (
    <WizardFieldFrame
      label={label}
      help={help}
      error={error}
      noteId={noteId}
      fieldClassName={fieldClassName}
      labelClassName={labelClassName}
    >
      <Input
        ref={inputRef}
        variant={error ? 'wizardError' : mono ? 'wizardMono' : 'wizard'}
        aria-invalid={error ? true : undefined}
        aria-describedby={hasNote ? noteId : undefined}
        {...props}
      />
    </WizardFieldFrame>
  )
}
