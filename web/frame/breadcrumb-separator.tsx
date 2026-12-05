import { RxChevronRight } from 'react-icons/rx'

import { cn } from '@s4wave/web/style/utils.js'

// separatorClassName sizes every separator to one slot with the chevron
// centered, so the space on both sides is the same whether or not the
// separator is clickable.
const separatorClassName =
  'text-bar-item-text flex h-full w-6 shrink-0 items-center justify-center [@media(pointer:coarse)]:w-11'

// BottomBarBreadcrumbSeparator draws the chevron between two bottom bar
// levels. With onClick it is a button that returns to the level before it.
export function BottomBarBreadcrumbSeparator({
  onClick,
}: {
  onClick?: () => void
}) {
  const chevron = <RxChevronRight className="size-3 opacity-50" aria-hidden />
  if (!onClick) {
    return (
      <span data-breadcrumb-separator className={separatorClassName}>
        {chevron}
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
        'hover:text-bar-item-text-hover focus-visible:ring-ring cursor-pointer outline-none focus-visible:ring-1',
      )}
    >
      {chevron}
    </button>
  )
}
