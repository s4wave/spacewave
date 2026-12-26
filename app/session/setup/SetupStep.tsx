import type { ComponentProps, ReactNode } from 'react'

import { CardButton } from '@s4wave/web/ui/CardButton.js'
import { Spinner } from '@s4wave/web/ui/loading/Spinner.js'
import { cn } from '@s4wave/web/style/utils.js'

/** SetupStepTone colors the mark above a step's title. */
type SetupStepTone = 'brand' | 'neutral' | 'error'

const markTones: Record<SetupStepTone, string> = {
  brand: 'bg-brand/10 text-brand',
  neutral: 'bg-foreground/5 text-foreground-alt',
  error: 'bg-destructive/10 text-destructive',
}

/** SetupStepCard is the card that holds one step of a setup flow. */
export function SetupStepCard({ children }: { children: ReactNode }) {
  return (
    <div className="border-foreground/10 bg-background-get-started w-full min-w-0 rounded-lg border p-4 sm:p-6">
      {children}
    </div>
  )
}

/** SetupStep stacks a step's header, content and actions at one rhythm. */
export function SetupStep({ className, ...props }: ComponentProps<'div'>) {
  return <div className={cn('space-y-6', className)} {...props} />
}

/**
 * SetupStepHeader names a step: a round mark, the title, and the one line the
 * person needs before acting.
 */
export function SetupStepHeader({
  icon,
  tone = 'brand',
  title,
  children,
}: {
  icon: ReactNode
  tone?: SetupStepTone
  title: string
  children?: ReactNode
}) {
  return (
    <header className="flex flex-col items-center text-center">
      <span
        aria-hidden
        className={cn(
          'mb-3 flex size-10 items-center justify-center rounded-full [&_svg]:size-5',
          markTones[tone],
        )}
      >
        {icon}
      </span>
      <h2 className="text-foreground text-lg leading-snug font-semibold tracking-tight text-balance">
        {title}
      </h2>
      {children ? (
        <div className="text-foreground-alt mt-1 max-w-full space-y-1 text-sm leading-normal text-pretty break-words">
          {children}
        </div>
      ) : null}
    </header>
  )
}

/** SetupStepActions is the row of a step's buttons, at its foot. */
export function SetupStepActions({ children }: { children: ReactNode }) {
  return <div className="flex gap-2">{children}</div>
}

/**
 * SetupStepButton is a step's button: the card button at a focused page's
 * height, sharing its row evenly. busy swaps the icon for a spinner and keeps
 * the label, so the button neither moves nor loses its name.
 */
export function SetupStepButton({
  busy = false,
  icon,
  className,
  ...props
}: ComponentProps<typeof CardButton> & { busy?: boolean }) {
  return (
    <CardButton
      icon={busy ? <Spinner /> : icon}
      aria-busy={busy || undefined}
      size="page"
      className={cn('min-w-0 flex-1', className)}
      {...props}
    />
  )
}

/** SetupStepWaiting is the live line of a step that waits on another device. */
export function SetupStepWaiting({ children }: { children: ReactNode }) {
  return (
    <p
      role="status"
      className="text-foreground-alt flex items-center justify-center gap-2 text-xs"
    >
      <span
        aria-hidden
        className="bg-brand size-2 shrink-0 rounded-full motion-safe:animate-pulse"
      />
      {children}
    </p>
  )
}

/** SetupStepError states why a step's last action failed. */
export function SetupStepError({ children }: { children: ReactNode }) {
  return (
    <p
      role="alert"
      className="text-destructive text-center text-sm text-pretty break-words"
    >
      {children}
    </p>
  )
}

/** VerificationEmoji shows the emoji a person compares across two devices. */
export function VerificationEmoji({ emoji }: { emoji: readonly string[] }) {
  return (
    <div
      role="group"
      aria-label="Verification emoji"
      className="grid grid-cols-3 gap-2"
    >
      {emoji.map((symbol, index) => (
        <div
          key={`${index}-${symbol}`}
          className="bg-foreground/5 flex h-16 items-center justify-center rounded-md text-3xl"
        >
          {symbol}
        </div>
      ))}
    </div>
  )
}
