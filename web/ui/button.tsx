import * as React from 'react'
import { Slot } from '@radix-ui/react-slot'

export type ButtonVariant =
  | 'default'
  | 'destructive'
  | 'outline'
  | 'secondary'
  | 'ghost'
  | 'link'
  | 'brandOutline'
  | 'quiet'
  | 'destructiveOutline'
  | 'dangerGhost'
  | 'brandGhost'
  | 'muted'
  | 'brandSoft'
  | 'selectedBrand'
  | 'capture'
  | 'unselectedRow'
  | 'selectedRow'
  | 'debugOutline'
  | 'debugGhost'
  | 'destructiveSubtle'
  | 'errorGhost'
  | 'selectedFinder'
  | 'unselectedFinder'
  | 'category'

export type ButtonSize =
  | 'default'
  | 'sm'
  | 'lg'
  | 'icon'
  | 'xs'
  | 'toolbar'
  | 'toolbarSm'
  | 'toolbarWide'
  | 'brandWide'
  | 'toolbarText'
  | 'compact8'
  | 'iconSm'
  | 'iconXs'
  | 'row'
  | 'finderRow'
  | 'commandRow'
  | 'category'

export interface ButtonVariantOptions {
  variant?: ButtonVariant | null
  size?: ButtonSize | null
  className?: string
}

/**
 * buttonVariants returns semantic @layer components classes for callers that
 * style non-Button elements with Button appearance.
 */
function buttonVariants({
  variant = 'default',
  size = 'default',
  className,
}: ButtonVariantOptions = {}): string {
  const v = variant ?? 'default'
  const s = size ?? 'default'
  const base = `sw-button sw-button--${v} sw-button--size-${s}`
  return className ? `${base} ${className}` : base
}

export interface ButtonProps extends React.ComponentPropsWithRef<'button'> {
  variant?: ButtonVariant | null
  size?: ButtonSize | null
  asChild?: boolean
}

function Button({
  className,
  variant = 'default',
  size = 'default',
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
      className={className ? `sw-button ${className}` : 'sw-button'}
      {...props}
    />
  )
}
Button.displayName = 'Button'

export { Button, buttonVariants }
