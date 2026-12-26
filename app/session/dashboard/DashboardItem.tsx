import type { ComponentType, ReactNode } from 'react'

import { cn } from '@s4wave/web/style/utils.js'
import { CopyButton } from '@s4wave/web/ui/CopyButton.js'
import { ExperimentalBadge } from '@s4wave/web/ui/ExperimentalBadge.js'
import { MiddleEllipsis } from '@s4wave/web/ui/MiddleEllipsis.js'
import { CommandItem } from '@s4wave/web/ui/command.js'

// IconTone sets a row's weight: brand marks what a person came for, a Space
// or the first thing to make, and muted marks the rest.
type IconTone = 'brand' | 'muted'

const tileTones: Record<IconTone, string> = {
  brand: 'bg-brand/10 text-brand group-data-[selected=true]:bg-brand/20',
  muted:
    'bg-foreground/5 text-foreground-alt group-data-[selected=true]:bg-foreground/10',
}

export interface DashboardItemProps {
  // value identifies the row to cmdk and must be unique in the list.
  value: string
  icon: ComponentType<{ className?: string }>
  iconTone?: IconTone
  label: string
  detail?: string
  // identifier is an ID the row shows and offers to copy.
  identifier?: string
  experimental?: boolean
  keywords?: readonly string[]
  onSelect: () => void
}

// DashboardItem is one row of a home page's list: an icon tile, a name, and
// one muted line. The whole row opens it.
export function DashboardItem({
  value,
  icon: Icon,
  iconTone = 'muted',
  label,
  detail,
  identifier,
  experimental,
  keywords,
  onSelect,
}: DashboardItemProps) {
  const item = (
    <CommandItem
      value={value}
      keywords={keywords && [...keywords]}
      variant={identifier ? 'dashboardIdentifier' : 'dashboard'}
      onSelect={onSelect}
    >
      <span
        aria-hidden
        className={cn(
          'flex size-8 shrink-0 items-center justify-center rounded-md transition-colors',
          tileTones[iconTone],
        )}
      >
        <Icon className="size-4 text-current" />
      </span>
      <div className="min-w-0 flex-1">
        <div className="flex items-center gap-1.5">
          <div
            className="text-foreground truncate text-sm font-medium"
            title={label}
          >
            {label}
          </div>
          {experimental && <ExperimentalBadge />}
        </div>
        {(detail || identifier) && (
          <div className="text-foreground-alt/70 flex min-w-0 items-center gap-1.5 text-xs">
            {detail && (
              <span className="truncate" title={detail}>
                {detail}
              </span>
            )}
            {detail && identifier && <span aria-hidden>·</span>}
            {identifier && (
              <MiddleEllipsis value={identifier} className="max-w-28" />
            )}
          </div>
        )}
      </div>
    </CommandItem>
  )

  if (!identifier) return item

  // The copy button is the row's sibling, so pressing it never opens the row.
  // A mouse sees it on the row it points at; a touch screen sees it always.
  return (
    <div className="group/row relative hidden has-[[cmdk-item]]:block">
      {item}
      <span className="absolute inset-y-0 right-1 flex items-center opacity-0 transition-opacity group-has-[[data-selected=true]]/row:opacity-100 focus-within:opacity-100 pointer-coarse:opacity-100">
        <CopyButton
          text={identifier}
          label={`Copy ${label} ID`}
          variant="toolbar"
          className="fine-pointer:size-7 size-11"
        />
      </span>
    </div>
  )
}

// DashboardGroupHeading is a list group's heading: its name, how many rows it
// holds, and one optional action at its right edge. onOpen makes the name open
// the thing it names.
export function DashboardGroupHeading({
  label,
  count,
  onOpen,
  action,
}: {
  label: string
  count?: number
  onOpen?: () => void
  action?: ReactNode
}) {
  return (
    <span className="flex w-full min-w-0 items-center gap-1.5">
      {onOpen ? (
        <button
          type="button"
          onClick={(e) => {
            e.stopPropagation()
            onOpen()
          }}
          className="hover:text-foreground focus-visible:outline-brand -my-1 min-h-6 min-w-6 cursor-pointer truncate rounded text-left transition-colors focus-visible:outline-2"
        >
          {label}
        </button>
      ) : (
        <span className="truncate">{label}</span>
      )}
      {!!count && <span className="font-normal tabular-nums">{count}</span>}
      {action && <span className="ml-auto shrink-0">{action}</span>}
    </span>
  )
}
