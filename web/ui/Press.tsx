// Press is the dense 24px button of a bar or card: GLaDOS's viewer bars
// introduced it, and the ported Beautiful UI cards draw their actions with it.
import type { ComponentProps, ReactNode } from 'react'

import { cn } from '@s4wave/web/style/utils.js'

/**
 * Press is a dense 24px button: an icon, and a label from a 28rem pane
 * unless always shows it at every size or the press has none. The label is
 * its accessible name at every size. primary tints it with the brand;
 * otherwise it is ghost, with no border until hovered.
 */
export function Press({
  icon,
  label,
  showLabel,
  primary,
  className,
  ...props
}: {
  icon?: ReactNode
  label: string
  /** showLabel is 'always', 'wide' (from a 28rem pane) or 'never'. */
  showLabel?: 'always' | 'wide' | 'never'
  primary?: boolean
} & Omit<ComponentProps<'button'>, 'children'>) {
  const shows = showLabel ?? 'wide'
  return (
    <button
      type="button"
      aria-label={label}
      className={cn(
        'text-foreground-alt hover:text-foreground focus-visible:outline-brand inline-flex h-6 min-w-6 shrink-0 cursor-pointer items-center justify-center gap-1 rounded-[3px] border text-xs font-medium whitespace-nowrap transition-colors focus-visible:outline-2 disabled:cursor-default disabled:opacity-45',
        primary
          ? 'border-brand/30 bg-brand/10 text-foreground hover:border-brand/50 hover:bg-brand/15'
          : 'hover:border-foreground/15 hover:bg-foreground/5 border-transparent',
        shows === 'always' && 'px-2',
        shows === 'wide' && '@min-[28rem]:px-2',
        className,
      )}
      {...props}
    >
      {icon}
      {shows === 'never' ? null : (
        <span className={cn(shows === 'wide' && 'hidden @min-[28rem]:inline')}>
          {label}
        </span>
      )}
    </button>
  )
}
