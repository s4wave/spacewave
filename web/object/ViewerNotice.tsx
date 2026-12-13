import type { ReactNode } from 'react'
import { LuCircleAlert, LuTriangleAlert } from 'react-icons/lu'

import { cn } from '@s4wave/web/style/utils.js'

// viewerNoticeTones fills a notice row: neutral for news, warning for a
// condition the owner should know about, alert for a failure or a
// destructive confirmation, and brand while the owner's input drives the
// object. The icon takes the tone's colour.
const viewerNoticeTones = {
  neutral: { row: 'bg-foreground/4', mark: 'text-foreground-alt' },
  warning: { row: 'bg-warning/8', mark: 'text-warning' },
  alert: { row: 'bg-destructive/6', mark: 'text-destructive' },
  brand: { row: 'bg-brand/8', mark: 'text-brand' },
} as const

// ViewerNoticeTone selects a notice row's fill and icon colour.
export type ViewerNoticeTone = keyof typeof viewerNoticeTones

// ViewerNoticeProps are the props of a ViewerNotice.
export interface ViewerNoticeProps {
  // testId sets the row's data-testid.
  testId?: string
  // role announces the row: status for news, alert for a failure.
  role?: 'status' | 'alert'
  // tone fills the row; neutral by default.
  tone?: ViewerNoticeTone
  // icon leads the row; warning and alert rows draw a default mark.
  icon?: ReactNode
  // actions are the row's presses, at its right edge.
  actions?: ReactNode
  // children are the notice's text.
  children: ReactNode
}

// ViewerNotice is one notice under a viewer's bar or atop its body, drawn as
// ViewerStatus draws a failure: a fact row tall, inset as the bar, filled and
// ruled below, its text a prose measure wide, and its presses at the row's
// right edge. Below a narrow pane the presses wrap under the text.
export function ViewerNotice({
  testId,
  role,
  tone = 'neutral',
  icon,
  actions,
  children,
}: ViewerNoticeProps) {
  const t = viewerNoticeTones[tone]
  return (
    <div
      data-testid={testId}
      data-tone={tone}
      role={role}
      className={cn(
        'viewer-inset-x min-h-viewer-fact-row border-foreground/8 text-foreground flex shrink-0 flex-wrap items-center gap-x-2 gap-y-1 border-b py-1 text-xs',
        t.row,
      )}
    >
      <span
        aria-hidden
        className={cn('flex shrink-0 [&_svg]:size-3.5', t.mark)}
      >
        {icon ?? defaultNoticeIcon(tone)}
      </span>
      <span className="max-w-prose min-w-0 flex-1 basis-48 leading-snug break-words">
        {children}
      </span>
      {actions ? (
        <span className="ml-auto flex shrink-0 flex-wrap items-center gap-1">
          {actions}
        </span>
      ) : null}
    </div>
  )
}

// defaultNoticeIcon is the mark a notice without its own icon draws.
function defaultNoticeIcon(tone: ViewerNoticeTone): ReactNode {
  if (tone === 'alert') return <LuCircleAlert />
  if (tone === 'warning') return <LuTriangleAlert />
  return null
}

// sectionHeadingInsets pads a section heading's label for each inset.
const sectionHeadingInsets = {
  viewer: 'viewer-inset-x',
  table: 'px-3.5',
  none: '',
} as const

// ViewerSectionHeadingProps are the props of a ViewerSectionHeading.
export interface ViewerSectionHeadingProps {
  // icon leads the heading.
  icon?: ReactNode
  // count follows the label in a quieter colour, such as a list's length.
  count?: number
  // ruled draws a rule above the heading, setting it apart from the fact
  // rows before it; on by default.
  ruled?: boolean
  // inset aligns the label: viewer insets it as the bar, table as a Table's
  // header cells, so the label starts on the column edge below it, and none
  // lines it up with a page column that has no inset of its own.
  inset?: 'viewer' | 'table' | 'none'
  // children are the heading's label.
  children: ReactNode
}

// ViewerSectionHeading heads a section of a viewer's body: an icon, its
// label and an optional count, a row tall, set apart from the fact rows
// above it by a subtle rule.
export function ViewerSectionHeading({
  icon,
  count,
  ruled = true,
  inset = 'viewer',
  children,
}: ViewerSectionHeadingProps) {
  return (
    <h3
      className={cn(
        'h-viewer-row text-foreground flex shrink-0 items-center gap-1.5 text-xs font-medium select-none [&_svg]:size-3.5 [&_svg]:shrink-0',
        sectionHeadingInsets[inset],
        ruled && 'border-foreground/8 mt-1 border-t',
      )}
    >
      {icon ? (
        <span aria-hidden className="flex shrink-0">
          {icon}
        </span>
      ) : null}
      {children}
      {count !== undefined ? (
        <span className="text-foreground-alt/70 font-normal tabular-nums">
          {count}
        </span>
      ) : null}
    </h3>
  )
}
