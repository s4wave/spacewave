// CardButton is the action button of a card. A viewer's bars keep the 24px
// Press; a card has the room for a 28px button that looks like one at rest.
import type { ComponentProps, ReactNode } from 'react'

import { cn } from '@s4wave/web/style/utils.js'

/** ButtonRank is a button's weight: a card has at most one primary. */
type ButtonRank = 'primary' | 'secondary' | 'quiet'

// RANK draws each weight. Every rank keeps a border, so buttons of two
// ranks side by side share one box, and only color answers the pointer.
const RANK: Record<ButtonRank, string> = {
  primary:
    'border-brand/40 bg-brand/20 text-foreground enabled:hover:border-brand/60 enabled:hover:bg-brand/30 enabled:active:bg-brand/15',
  secondary:
    'border-foreground/10 bg-foreground/5 text-foreground enabled:hover:border-foreground/20 enabled:hover:bg-foreground/10 enabled:active:bg-foreground/5',
  quiet:
    'text-foreground-alt enabled:hover:text-foreground enabled:hover:bg-foreground/8 enabled:active:bg-foreground/5 border-transparent',
}

/**
 * CardButton is a 28px button of a card. label is its accessible name, and
 * its text unless children replace it or iconOnly leaves a square with the
 * icon alone. rank defaults to secondary.
 */
export function CardButton({
  icon,
  label,
  iconOnly,
  rank = 'secondary',
  className,
  children,
  ...props
}: {
  icon?: ReactNode
  label: string
  iconOnly?: boolean
  rank?: ButtonRank
} & ComponentProps<'button'>) {
  return (
    <button
      type="button"
      aria-label={label}
      className={cn(
        'h-7 rounded-md focus-visible:outline-brand inline-flex shrink-0 cursor-pointer items-center justify-center gap-1.5 border text-xs font-medium whitespace-nowrap transition-colors duration-150 focus-visible:outline-2 focus-visible:outline-offset-2 disabled:cursor-default disabled:opacity-45',
        iconOnly ? 'w-7' : 'px-3',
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
