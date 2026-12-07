import { useCallback, type FocusEvent } from 'react'

import { WizardField } from './WizardField.js'

export interface WizardNameFieldProps {
  value: string
  onChange: (name: string) => void
  label?: string
  placeholder?: string
  help?: string
  // error says why the name cannot be used, in place of help.
  error?: string
  // selectOnFocus selects a suggested default name so typing replaces it.
  selectOnFocus?: boolean
}

/**
 * WizardNameField is the name of the object a wizard creates. It takes focus
 * when its step opens, since naming is the step's first task.
 */
export function WizardNameField({
  value,
  onChange,
  label = 'Name',
  placeholder,
  help,
  error,
  selectOnFocus = false,
}: WizardNameFieldProps) {
  const handleRef = useCallback(
    (node: HTMLInputElement | null) => {
      node?.focus()
      if (selectOnFocus) node?.select()
    },
    [selectOnFocus],
  )
  const handleFocus = useCallback(
    (event: FocusEvent<HTMLInputElement>) => {
      if (selectOnFocus) event.currentTarget.select()
    },
    [selectOnFocus],
  )

  return (
    <WizardField
      inputRef={handleRef}
      label={label}
      value={value}
      onChange={(e) => onChange(e.target.value)}
      placeholder={placeholder}
      help={help}
      error={error}
      onFocus={handleFocus}
    />
  )
}
