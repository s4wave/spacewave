import * as React from 'react'
import { Slot } from '@radix-ui/react-slot'

export type BadgeVariant =
  | 'default'
  | 'secondary'
  | 'destructive'
  | 'outline'
  | 'subtle'
  | 'conflict'
  | 'brand'
  | 'success'
  | 'muted'
  | 'release'

export interface BadgeVariantOptions {
  variant?: BadgeVariant | null
  className?: string
}

function badgeVariants({
  variant = 'default',
  className,
}: BadgeVariantOptions = {}): string {
  const v = variant ?? 'default'
  const base = `sw-badge sw-badge--${v}`
  return className ? `${base} ${className}` : base
}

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

export { Badge, badgeVariants }
