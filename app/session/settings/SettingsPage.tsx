import type { ReactNode } from 'react'

import { cn } from '@s4wave/web/style/utils.js'
import { BackButton } from '@s4wave/web/ui/BackButton.js'

export interface SettingsPageProps {
  // icon is the h-5 leading icon of the title row.
  icon: ReactNode
  title: string
  // description is one muted line under the title. Leave it out when the
  // title already says what the page is.
  description?: ReactNode
  // actions sit beside the title.
  actions?: ReactNode
  onBack: () => void
  backDisabled?: boolean
  children: ReactNode
}

// SettingsPage is the focused-page frame shared by the session settings
// routes: the dashboard's canvas, a floating Back action, and one centered
// column with an icon and title row over groups spaced by space-y-6.
export function SettingsPage({
  icon,
  title,
  description,
  actions,
  onBack,
  backDisabled,
  children,
}: SettingsPageProps) {
  return (
    <div className="bg-background-landing relative flex h-full min-h-0 w-full flex-1 items-start justify-center overflow-y-auto pt-16 pb-10">
      <BackButton floating onClick={onBack} disabled={backDisabled}>
        Back
      </BackButton>
      <main className="w-full max-w-md px-4">
        <header className="mb-6 flex items-center gap-2">
          <span
            className="text-foreground flex shrink-0 [&>svg]:size-5"
            aria-hidden="true"
          >
            {icon}
          </span>
          <div className="min-w-0 flex-1">
            <h1 className="text-foreground text-lg font-semibold tracking-tight select-none">
              {title}
            </h1>
            {description && (
              <p className="text-foreground-alt/60 text-xs leading-relaxed">
                {description}
              </p>
            )}
          </div>
          {actions && <div className="flex shrink-0 gap-1.5">{actions}</div>}
        </header>
        <div className="space-y-6">{children}</div>
      </main>
    </div>
  )
}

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
  const id = `settings-section-${title.toLowerCase().replace(/[^a-z0-9]+/g, '-')}`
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
            <p className="text-foreground-alt/60 mt-0.5 text-xs leading-relaxed">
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
