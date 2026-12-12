import * as React from 'react'
import { Slot } from '@radix-ui/react-slot'

import type { BadgeVariant } from './badge-variants.js'

export type { BadgeVariant, BadgeVariantOptions } from './badge-variants.js'

export interface BadgeProps extends React.ComponentProps<'span'> {
  variant?: BadgeVariant | null
  asChild?: boolean
}

function Badge({
  className,
  variant = 'default',
  asChild = false,
  ...props
}: BadgeProps) {
  const Comp = asChild ? Slot : 'span'
  const v = variant ?? 'default'

  return (
    <Comp
      data-slot="badge"
      data-variant={v}
      className={className ? `sw-badge ${className}` : 'sw-badge'}
      {...props}
    />
  )
}

export { Badge }
