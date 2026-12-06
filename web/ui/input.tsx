import * as React from 'react'

export type InputVariant =
  | 'config'
  | 'configCompact'
  | 'search'
  | 'searchPanel'
  | 'command'
  | 'displayName'
  | 'plugin'
  | 'toolbar'
  | 'configMono'
  | 'wizard'
  | 'wizardError'
  | 'wizardMono'

export interface InputProps extends React.ComponentProps<'input'> {
  variant?: InputVariant | null
}

function Input({ className, type, variant, ...props }: InputProps) {
  return (
    <input
      type={type}
      data-slot="input"
      data-variant={variant ?? undefined}
      className={className ? `sw-input ${className}` : 'sw-input'}
      {...props}
    />
  )
}

export { Input }
