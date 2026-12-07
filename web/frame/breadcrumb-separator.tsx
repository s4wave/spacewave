import { RxChevronRight } from 'react-icons/rx'

import { cn } from '@s4wave/web/style/utils.js'

// separatorClassName sizes every separator to one slot with the chevron
// centered, so the space on both sides is the same whether or not the
// separator is clickable.
const separatorClassName =
  'text-bar-item-text flex h-full w-4 shrink-0 items-center justify-center [@media(pointer:coarse)]:w-11'

// BottomBarBreadcrumbSeparator draws the chevron between two bottom bar
// levels. With onClick it is a button that returns to the level before it.
export function BottomBarBreadcrumbSeparator({
  onClick,
}: {
  onClick?: () => void
}) {
  if (!onClick) {
    return (
      <span data-breadcrumb-separator className={separatorClassName}>
        <RxChevronRight className="size-3 opacity-50" aria-hidden />
      </span>
    )
  }
  return (
    <button
      type="button"
      data-breadcrumb-separator
      aria-label="Go up a level"
      title="Go up a level"
      onClick={onClick}
      className={cn(
        separatorClassName,
        'group glow-on-hover hover:bg-foreground/10 hover:text-bar-item-text-hover focus-visible:ring-ring relative cursor-pointer overflow-hidden rounded-sm transition-colors duration-150 outline-none focus-visible:ring-1',
      )}
    >
      <RxChevronRight
        className="size-3 opacity-50 transition-opacity duration-150 group-hover:opacity-100"
        aria-hidden
      />
    </button>
  )
}
