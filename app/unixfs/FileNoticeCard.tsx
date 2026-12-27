import type { ReactNode } from 'react'

/**
 * FileNoticeCard stands in the pane for a file with nothing to draw, such as a
 * link or a kind of file without a preview: what it is, what a person can do
 * about it, and the press that does it.
 */
export function FileNoticeCard({
  icon,
  title,
  action,
  children,
}: {
  icon: ReactNode
  title: string
  action?: ReactNode
  children: ReactNode
}) {
  return (
    <div className="flex min-h-0 flex-1 overflow-auto p-4">
      <div className="border-foreground/6 bg-background-card/30 m-auto flex w-full max-w-sm items-start gap-3 rounded-lg border p-3.5">
        <span
          aria-hidden
          className="bg-foreground/5 text-foreground-alt/70 flex size-8 shrink-0 items-center justify-center rounded-md [&_svg]:size-4"
        >
          {icon}
        </span>
        <div className="min-w-0 flex-1">
          <h3 className="text-foreground text-xs font-medium select-none">
            {title}
          </h3>
          <div className="text-foreground-alt/70 mt-0.5 space-y-1 text-xs leading-relaxed">
            {children}
          </div>
          {action && <div className="mt-3 flex">{action}</div>}
        </div>
      </div>
    </div>
  )
}
