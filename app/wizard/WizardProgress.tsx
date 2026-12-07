import { LuCircle, LuCircleCheck, LuCircleDot } from 'react-icons/lu'

import { cn } from '@s4wave/web/style/utils.js'

export interface WizardProgressProps {
  // steps names each step in order.
  steps: readonly string[]
  // step is the index of the current step.
  step: number
}

/**
 * WizardProgress lists a wizard's steps with the current one marked: a check
 * for a done step, a brand dot for the current one and a ring for the rest.
 * Each mark sits in the bar's icon column, so the current step's name starts
 * under the bar's title. In a narrow pane only the current step keeps its
 * name, so the list never wraps.
 */
export function WizardProgress({ steps, step }: WizardProgressProps) {
  return (
    <ol
      aria-label="Steps"
      className="flex min-w-0 items-center gap-2 text-xs select-none"
    >
      {steps.map((name, index) => {
        const current = index === step
        const done = index < step
        const Mark = done ? LuCircleCheck : current ? LuCircleDot : LuCircle
        return (
          <li
            key={name}
            aria-current={current ? 'step' : undefined}
            className={cn(
              'flex min-w-0 items-center gap-2',
              current ? 'text-foreground font-medium' : 'text-foreground-alt',
            )}
          >
            {index > 0 && (
              <span
                aria-hidden
                className="bg-foreground/15 h-px w-4 shrink-0"
              />
            )}
            <Mark
              aria-hidden
              className={cn('size-3.5 shrink-0', current && 'text-brand')}
            />
            <span
              className={cn(
                'truncate',
                !current && 'sr-only @pane-md:not-sr-only',
              )}
            >
              {name}
              {done && <span className="sr-only"> (done)</span>}
            </span>
          </li>
        )
      })}
    </ol>
  )
}
