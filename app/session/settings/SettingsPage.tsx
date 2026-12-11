import type { ReactNode } from 'react'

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
