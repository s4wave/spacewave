import type { ReactNode } from 'react'
import { LuArrowRight, LuChevronRight } from 'react-icons/lu'

import type { Result } from '@go/github.com/s4wave/spacewave/forge/value/value.pb.js'
import { StateBadge } from '@s4wave/web/forge/StateBadge.js'
import { cn } from '@s4wave/web/style/utils.js'

import { formatAge, useForgeOpen } from './forge-format.js'
import { forgeStatusLabel, type ForgeKind } from './forge-status.js'

// ForgeRowProps configures a ForgeRow.
export interface ForgeRowProps {
  // icon marks the row's kind when it has no disclosure.
  icon: ReactNode
  // name is the row's first line.
  name: string
  // secondary is the row's muted second line, such as a failure or a key.
  // It truncates instead of wrapping.
  secondary?: string
  // alert draws the second line in the destructive colour, for a failure.
  alert?: boolean
  // meta is the fixed-width column before the badge, such as an age.
  meta?: ReactNode
  // badge is the row's status chip.
  badge?: ReactNode
  // onOpen opens the row's object. Without it the name is plain text.
  onOpen?: () => void
  // openLabel names the open press for assistive technology.
  openLabel?: string
  // expanded and onToggle make the row a disclosure: the leading column is
  // a chevron press and children show under the row while expanded.
  expanded?: boolean
  onToggle?: () => void
  // trailing is a press after the badge, such as Start.
  trailing?: ReactNode
  children?: ReactNode
  testId?: string
}

// rowGrid is the one grid every Forge row shares, so the glyph, meta and
// badge columns line up down a list whatever the names are. The badge cell
// keeps a pill's width when it is empty, so a row without a badge keeps its
// age where the others have theirs.
const rowGrid =
  'viewer-inset-x grid min-h-viewer-fact-row grid-cols-forge-row items-center gap-x-2 py-1'

// ForgeRow is one Forge object in a list: a glyph or disclosure, the name
// over a truncating second line, a meta column and the status badge. A
// disclosure row opens its detail in place, under the row, so the person
// reads the next level without leaving the viewer.
export function ForgeRow({
  icon,
  name,
  secondary,
  alert,
  meta,
  badge,
  onOpen,
  openLabel,
  expanded,
  onToggle,
  trailing,
  children,
  testId,
}: ForgeRowProps) {
  const label = (
    <span className="flex min-w-0 flex-col">
      <span className="text-foreground truncate text-xs font-medium">
        {name}
      </span>
      {secondary ? (
        <span
          className={cn(
            'truncate text-xs',
            alert ? 'text-destructive' : 'text-foreground-alt',
          )}
          title={secondary}
        >
          {secondary}
        </span>
      ) : null}
    </span>
  )
  return (
    <li
      data-testid={testId}
      className="border-foreground/6 border-b last:border-b-0"
    >
      <div className={cn(rowGrid, 'hover:bg-foreground/3 transition-colors')}>
        {onToggle ? (
          <button
            type="button"
            aria-expanded={!!expanded}
            aria-label={expanded ? `Hide ${name}` : `Show ${name}`}
            title={expanded ? `Hide ${name}` : `Show ${name}`}
            onClick={onToggle}
            className="focus-ring text-foreground-alt hover:text-foreground hover:bg-foreground/5 flex size-6 items-center justify-center rounded transition-colors"
          >
            <LuChevronRight
              aria-hidden
              className={cn(
                'size-3.5 transition-transform duration-150 ease-out',
                expanded && 'rotate-90',
              )}
            />
          </button>
        ) : (
          <span
            aria-hidden
            className="text-foreground-alt flex size-6 items-center justify-center [&_svg]:size-3.5"
          >
            {icon}
          </span>
        )}
        {onOpen ? (
          <button
            type="button"
            onClick={onOpen}
            aria-label={openLabel}
            className="focus-ring hover:[&>span>span:first-child]:text-brand min-w-0 rounded text-left"
          >
            {label}
          </button>
        ) : (
          label
        )}
        <span className="text-foreground-alt flex min-w-16 justify-end text-xs tabular-nums">
          {meta}
        </span>
        <span className="flex min-w-22 items-center justify-end gap-1">
          {badge}
          {trailing}
        </span>
      </div>
      {expanded && children ? (
        <div className="border-foreground/6 bg-foreground/2 border-t">
          {children}
        </div>
      ) : null}
    </li>
  )
}

// ForgeList is the list ForgeRows sit in.
export function ForgeList({
  label,
  children,
}: {
  label: string
  children: ReactNode
}) {
  return (
    <ul aria-label={label} className="flex flex-col">
      {children}
    </ul>
  )
}

// ForgeQuiet is a muted line in place of a list, such as an empty or
// loading state, inset as the rows are.
export function ForgeQuiet({
  icon,
  children,
}: {
  icon?: ReactNode
  children: ReactNode
}) {
  return (
    <div className="viewer-inset-x min-h-viewer-fact-row text-foreground-alt flex items-center gap-2 py-1 text-xs [&_svg]:size-3.5">
      {icon ? (
        <span aria-hidden className="flex shrink-0">
          {icon}
        </span>
      ) : null}
      <span className="min-w-0 truncate">{children}</span>
    </div>
  )
}

// ForgeTime draws a date as its age with the exact time in its title.
export function ForgeTime({ date }: { date?: Date }) {
  if (!date || Number.isNaN(date.getTime()) || date.getTime() <= 0) return null
  return (
    <time dateTime={date.toISOString()} title={date.toLocaleString()}>
      {formatAge(date)}
    </time>
  )
}

// OpenPress is a fact row's control that opens the object the fact names.
export function OpenPress({
  objectKey,
  label,
}: {
  objectKey: string
  label: string
}) {
  const open = useForgeOpen()
  if (!open) return null
  return (
    <button
      type="button"
      aria-label={`Open ${label}`}
      title={`Open ${label}`}
      onClick={() => open(objectKey)}
      className="focus-ring text-foreground-alt hover:text-foreground hover:bg-foreground/5 flex size-6 items-center justify-center rounded transition-colors"
    >
      <LuArrowRight aria-hidden className="size-3.5" />
    </button>
  )
}

// ForgeStatusBadge draws a record's status as a StateBadge, with a
// completed record worded as its outcome.
export function ForgeStatusBadge({
  kind,
  state,
  result,
  variant,
}: {
  kind: ForgeKind
  state?: number
  result?: Result
  variant?: 'pill' | 'dot'
}) {
  const label = forgeStatusLabel(kind, state, result)
  return <StateBadge state={0} labels={{ 0: label }} variant={variant} />
}

// RowPress is a labeled press at a row's end, such as Start. It keeps one
// width so presses line up down a list.
export function RowPress({
  label,
  icon,
  onClick,
  disabled,
}: {
  label: string
  icon?: ReactNode
  onClick: () => void
  disabled?: boolean
}) {
  return (
    <button
      type="button"
      onClick={onClick}
      aria-disabled={disabled || undefined}
      className="focus-ring border-brand/30 bg-brand/10 text-foreground hover:border-brand/50 hover:bg-brand/15 inline-flex h-6 min-w-16 items-center justify-center gap-1 rounded border px-2 text-xs transition-colors aria-disabled:pointer-events-none aria-disabled:opacity-50 [&_svg]:size-3"
    >
      {icon}
      {label}
    </button>
  )
}
