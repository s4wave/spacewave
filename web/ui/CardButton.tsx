// CardButton is the action button of a card. A viewer's bars keep the 24px
// Press; a card has the room for a 28px button that looks like one at rest.
import type { ComponentProps, ReactNode } from 'react'

import { cn } from '@s4wave/web/style/utils.js'

/**
 * ButtonRank is a button's weight: a card has at most one primary, or one
 * destructive in its place when the answer deletes something.
 */
type ButtonRank = 'primary' | 'secondary' | 'quiet' | 'destructive'

/** ButtonSize is card for a card's 28px button, page for a focused page's. */
type ButtonSize = 'card' | 'page'

// RANK draws each weight. Every rank keeps a border, so buttons of two
// ranks side by side share one box, and only color answers the pointer.
const RANK: Record<ButtonRank, string> = {
  primary:
    'border-brand/40 bg-brand/20 text-foreground enabled:hover:border-brand/60 enabled:hover:bg-brand/30 enabled:active:bg-brand/15',
  secondary:
    'border-foreground/10 bg-foreground/5 text-foreground enabled:hover:border-foreground/20 enabled:hover:bg-foreground/10 enabled:active:bg-foreground/5',
  quiet:
    'text-foreground-alt enabled:hover:text-foreground enabled:hover:bg-foreground/8 enabled:active:bg-foreground/5 border-transparent',
  destructive:
    'border-destructive/30 bg-destructive/10 text-foreground enabled:hover:border-destructive/50 enabled:hover:bg-destructive/15 enabled:active:bg-destructive/10',
}

// SIZE sets each height with its type and icon; a coarse pointer raises the
// page button to a 44px target.
const SIZE: Record<ButtonSize, string> = {
  card: 'h-7 gap-1.5 text-xs',
  page: 'h-9 gap-2 text-sm pointer-coarse:h-11 [&_svg]:size-4 [&_svg]:shrink-0',
}

// SQUARE is the width of an icon-only button at each size.
const SQUARE: Record<ButtonSize, string> = {
  card: 'w-7',
  page: 'w-9 pointer-coarse:w-11',
}

/**
 * CardButton is a button of a card, 28px tall, or 36px at size page where the
 * card is a focused page's one task. label is its accessible name, and
 * its text unless children replace it or iconOnly leaves a square with the
 * icon alone. rank defaults to secondary.
 */
export function CardButton({
  icon,
  label,
  iconOnly,
  rank = 'secondary',
  size = 'card',
  className,
  children,
  ...props
}: {
  icon?: ReactNode
  label: string
  iconOnly?: boolean
  rank?: ButtonRank
  size?: ButtonSize
} & ComponentProps<'button'>) {
  return (
    <button
      type="button"
      aria-label={label}
      className={cn(
        'rounded-md focus-visible:outline-brand inline-flex shrink-0 cursor-pointer items-center justify-center border font-medium whitespace-nowrap transition-colors duration-150 focus-visible:outline-2 focus-visible:outline-offset-2 disabled:cursor-default disabled:opacity-45',
        SIZE[size],
        iconOnly ? SQUARE[size] : 'px-3',
        RANK[rank],
        className,
      )}
      {...props}
    >
      {icon}
      {iconOnly ? null : (children ?? label)}
    </button>
  )
}
