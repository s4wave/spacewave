import * as React from 'react'
import { Slot } from '@radix-ui/react-slot'

import type { ButtonSize, ButtonVariant } from './button-variants.js'

export type {
  ButtonSize,
  ButtonVariant,
  ButtonVariantOptions,
} from './button-variants.js'

export interface ButtonProps extends React.ComponentPropsWithRef<'button'> {
  variant?: ButtonVariant | null
  size?: ButtonSize | null
  pressed?: boolean
  asChild?: boolean
}

function Button({
  className,
  variant = 'default',
  size = 'default',
  pressed,
  asChild = false,
  ...props
}: ButtonProps) {
  const Comp = asChild ? Slot : 'button'
  const v = variant ?? 'default'
  const s = size ?? 'default'
  return (
    <Comp
      data-slot="button"
      data-variant={v}
      data-size={s}
      data-pressed={pressed ? 'true' : undefined}
      aria-pressed={pressed !== undefined ? pressed : props['aria-pressed']}
      className={className ? `sw-button ${className}` : 'sw-button'}
      {...props}
    />
  )
}
Button.displayName = 'Button'

export { Button }
