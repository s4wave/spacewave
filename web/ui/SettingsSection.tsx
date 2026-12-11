import { useId, type ReactNode } from 'react'

import { cn } from '@s4wave/web/style/utils.js'

export interface SettingsSectionProps {
  title: string
  // description is one muted line under the title, only where the title
  // alone leaves the reader unsure what the section holds.
  description?: ReactNode
  action?: ReactNode
  className?: string
  children: ReactNode
}

// SettingsSection is one titled group on a settings page: a 12px section
// heading with an optional action beside it, over its content.
export function SettingsSection({
  title,
  description,
  action,
  className,
  children,
}: SettingsSectionProps) {
  const id = useId()
  return (
    <section aria-labelledby={id} className={className}>
      <div className="mb-2 flex min-h-7 items-center justify-between gap-3">
        <div className="min-w-0">
          <h2
            id={id}
            className="text-foreground text-xs font-medium select-none"
          >
            {title}
          </h2>
          {description && (
            <p className="text-foreground-alt/60 mt-0.5 max-w-prose text-xs leading-relaxed">
              {description}
            </p>
          )}
        </div>
        {action}
      </div>
      {children}
    </section>
  )
}

// SettingsCard is the solid level-1 card that holds a section's rows,
// divided by hairlines.
export function SettingsCard({
  className,
  children,
}: {
  className?: string
  children: ReactNode
}) {
  return (
    <div
      className={cn(
        'border-foreground/6 bg-background-card/30 divide-foreground/6 divide-y rounded-lg border',
        className,
      )}
    >
      {children}
    </div>
  )
}

// SettingsRow is one row of a SettingsCard: a title over one muted line,
// with its action at the right edge in a fixed-width slot so the actions of
// stacked rows line up. A failed row turns the line into an alert.
export function SettingsRow({
  title,
  description,
  failed,
  action,
}: {
  title: string
  description: string
  failed?: boolean
  action: ReactNode
}) {
  return (
    <div className="flex items-center justify-between gap-3 px-3.5 py-3">
      <div className="min-w-0">
        <h3 className="text-foreground truncate text-xs font-medium select-none">
          {title}
        </h3>
        <p
          role={failed ? 'alert' : undefined}
          className={cn(
            'mt-0.5 truncate text-xs',
            failed ? 'text-destructive' : 'text-foreground-alt/60',
          )}
        >
          {description}
        </p>
      </div>
      <div className="flex w-24 shrink-0 justify-end">{action}</div>
    </div>
  )
}
