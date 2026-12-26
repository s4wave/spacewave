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
// stacked rows line up. A failed row turns the line into an alert. wrapTitle
// shows a long title whole, for a row whose cut title could mislead.
export function SettingsRow({
  title,
  wrapTitle,
  description,
  failed,
  action,
}: {
  title: string
  wrapTitle?: boolean
  description: string
  failed?: boolean
  action: ReactNode
}) {
  return (
    <div className="flex items-center justify-between gap-3 px-3.5 py-3">
      <div className="min-w-0">
        <h3
          className={cn(
            'text-foreground text-xs font-medium select-none',
            !wrapTitle && 'truncate',
          )}
        >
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

// SettingsBlock is a free-form row of a SettingsCard: sentences, a field or
// facts that do not fit the title, line and action of a SettingsRow, padded as
// one. facts tightens the block for a FactList, whose rows carry their own
// height. The block owns its padding; callers space its children in a wrapper.
export function SettingsBlock({
  facts,
  children,
}: {
  facts?: boolean
  children: ReactNode
}) {
  return (
    <div className={cn('px-3.5', facts ? 'py-1.5' : 'py-3')}>{children}</div>
  )
}

// SettingsChoices is a set of SettingsChoice rows in a SettingsCard, of which
// one is selected. label names the question for assistive technology, as the
// section heading names it on screen.
export function SettingsChoices({
  label,
  children,
}: {
  label: string
  children: ReactNode
}) {
  return (
    <div role="radiogroup" aria-label={label} className="py-1">
      {children}
    </div>
  )
}

// SettingsChoice is one answer in a SettingsChoices set: a radio mark, the
// answer, and one or two lines saying what it means. The selected answer
// stays at full strength whether or not it can change, so a reader who may not
// change the setting still reads its value. An answer that cannot be chosen
// is dimmed.
export function SettingsChoice({
  selected,
  onSelect,
  label,
  description,
  disabled,
}: {
  selected: boolean
  onSelect: () => void
  label: string
  description: string
  disabled?: boolean
}) {
  return (
    <button
      type="button"
      role="radio"
      aria-checked={selected}
      onClick={onSelect}
      disabled={disabled}
      className={cn(
        'flex w-full items-start gap-3 px-3.5 py-2 text-left transition-colors',
        'focus-visible:outline-brand focus-visible:outline-2 focus-visible:-outline-offset-2',
        'enabled:hover:bg-foreground/4 disabled:cursor-default',
        disabled && !selected && 'cursor-not-allowed opacity-60',
      )}
    >
      <span
        aria-hidden
        className={cn(
          'mt-0.5 flex size-4 shrink-0 items-center justify-center rounded-full border-2',
          selected ? 'border-brand' : 'border-foreground/30',
        )}
      >
        {selected && <span className="bg-brand size-2 rounded-full" />}
      </span>
      <span className="min-w-0 flex-1">
        <span className="text-foreground block text-xs font-medium select-none">
          {label}
        </span>
        <span className="text-foreground-alt/60 mt-0.5 block text-xs leading-relaxed">
          {description}
        </span>
      </span>
    </button>
  )
}
