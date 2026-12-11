import type { ReactNode } from 'react'
import { LuCheck, LuCircleDashed } from 'react-icons/lu'

import { cn } from '@s4wave/web/style/utils.js'
import { ProgressBar } from '@s4wave/web/ui/loading/ProgressBar.js'
import { Spinner } from '@s4wave/web/ui/loading/Spinner.js'

interface AuthProgressCardProps {
  title: string
  detail: string
  steps: string[]
  // activeStep is the index of the running step. Earlier steps show as done
  // and later steps as pending. Defaults to the first step.
  activeStep?: number
  // status is the live region text that assistive technology announces when
  // it changes. Defaults to the title.
  status?: ReactNode
  // children render below the steps, outside the live region, for content
  // that changes too often to announce, such as an elapsed timer.
  children?: ReactNode
  className?: string
}

// stepStatusText names each step state for assistive technology.
const stepStatusText = {
  done: 'done',
  active: 'in progress',
  pending: 'pending',
} as const

// AuthProgressCard shows honest indeterminate progress for auth flows whose
// crypto and provider work does not expose reliable percent completion. The
// steps show only how far the flow got, never a percentage.
export function AuthProgressCard({
  title,
  detail,
  steps,
  activeStep = 0,
  status,
  children,
  className,
}: AuthProgressCardProps) {
  return (
    <div
      className={cn(
        'border-foreground/6 bg-background-card/30 rounded-lg border p-3.5',
        className,
      )}
    >
      <div className="flex items-start gap-3">
        <div className="bg-brand/10 text-brand flex size-8 shrink-0 items-center justify-center rounded-md">
          <Spinner size="md" />
        </div>
        <div className="min-w-0 flex-1">
          <div className="text-foreground text-sm font-semibold tracking-tight">
            {title}
          </div>
          <div className="text-foreground-alt/60 mt-0.5 text-xs leading-relaxed">
            {detail}
          </div>
          <div className="mt-2.5">
            <ProgressBar indeterminate />
          </div>

          <ol className="mt-3 space-y-1.5">
            {steps.map((step, index) => {
              let state: keyof typeof stepStatusText = 'pending'
              if (index < activeStep) state = 'done'
              if (index === activeStep) state = 'active'
              return (
                <li
                  key={step}
                  aria-current={state === 'active' ? 'step' : undefined}
                  data-step-state={state}
                  className={cn(
                    'flex items-center gap-2 text-xs transition-colors',
                    state === 'active' && 'text-foreground',
                    state === 'done' && 'text-foreground-alt',
                    state === 'pending' && 'text-foreground-alt/50',
                  )}
                >
                  <div
                    className={cn(
                      'flex size-5 shrink-0 items-center justify-center rounded-md',
                      state === 'active' && 'bg-brand/10 text-brand',
                      state === 'done' && 'bg-success/10 text-success',
                      state === 'pending' && 'bg-foreground/5',
                    )}
                  >
                    {state === 'active' && <Spinner size="sm" />}
                    {state === 'done' && (
                      <LuCheck className="size-3" aria-hidden="true" />
                    )}
                    {state === 'pending' && (
                      <LuCircleDashed className="size-3" aria-hidden="true" />
                    )}
                  </div>
                  <span>{step}</span>
                  <span className="sr-only">({stepStatusText[state]})</span>
                </li>
              )
            })}
          </ol>

          <div
            role="status"
            aria-live="polite"
            className={cn(
              status === undefined
                ? 'sr-only'
                : 'text-foreground-alt mt-3 text-xs leading-relaxed',
            )}
          >
            {status ?? title}
          </div>

          {children}
        </div>
      </div>
    </div>
  )
}
