import type { ReactNode } from 'react'
import { LuCircleAlert } from 'react-icons/lu'

import { cn } from '@s4wave/web/style/utils.js'

// noticeTones fills a notice row: neutral for news, alert for a failure or a
// destructive confirmation. The icon takes the tone's colour.
const noticeTones = {
  neutral: { row: 'bg-foreground/4', mark: 'text-foreground-alt' },
  alert: { row: 'bg-destructive/6', mark: 'text-destructive' },
} as const

// DeviceNoticeTone selects a notice row's fill.
export type DeviceNoticeTone = keyof typeof noticeTones

// DeviceNotice is one notice under a Device or SSH Host viewer's bar, drawn
// as the sandbox viewer draws its notices: a fact row tall, inset as the bar,
// filled and ruled below, its text a prose measure wide, and its presses at
// the row's right edge. Below a narrow pane the presses wrap under the text.
export function DeviceNotice({
  testId,
  role,
  tone = 'neutral',
  icon,
  actions,
  children,
}: {
  testId?: string
  role?: 'status' | 'alert'
  tone?: DeviceNoticeTone
  icon?: ReactNode
  actions?: ReactNode
  children: ReactNode
}) {
  const t = noticeTones[tone]
  return (
    <div
      data-testid={testId}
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
        {icon ?? (tone === 'alert' ? <LuCircleAlert /> : null)}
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
