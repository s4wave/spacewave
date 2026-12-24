import { LuCircleAlert, LuCircleCheck, LuCloud } from 'react-icons/lu'

import { cn } from '@s4wave/web/style/utils.js'
import { Button } from '@s4wave/web/ui/button.js'

import { ProgressBar } from './ProgressBar.js'
import { Spinner } from './Spinner.js'
import type { LoadingState, LoadingView } from './types.js'

interface LoadingCardProps {
  view: LoadingView
  className?: string
}

const tileTone: Record<LoadingState, string> = {
  loading: 'bg-foreground/5 text-foreground-alt',
  active: 'bg-brand/10 text-brand',
  synced: 'bg-foreground/5 text-brand',
  error: 'bg-destructive/10 text-destructive',
}

// LoadingCardProgress renders the progress bar, or the transfer rates when no
// progress is known.
function LoadingCardProgress({ view }: { view: LoadingView }) {
  if (view.progress !== undefined || view.progressIndeterminate) {
    return (
      <div className="mt-3">
        <ProgressBar
          value={view.progress === undefined ? undefined : view.progress * 100}
          indeterminate={view.progressIndeterminate}
          rate={view.rate?.down ?? view.rate?.up}
        />
      </div>
    )
  }
  if (!view.rate) return null

  return (
    <dl className="mt-3 grid max-w-64 grid-cols-2 gap-4">
      <RateFact label="Upload" value={view.rate.up ?? '0 B/s'} />
      <RateFact label="Download" value={view.rate.down ?? '0 B/s'} />
    </dl>
  )
}

// LoadingCardActions renders the retry and cancel buttons that the view offers.
function LoadingCardActions({ view }: { view: LoadingView }) {
  if (!view.onRetry && !view.onCancel) return null

  return (
    <div className="mt-3 flex gap-2">
      {view.onRetry ? (
        <Button
          type="button"
          variant="outline"
          size="xs"
          onClick={view.onRetry}
        >
          {view.retryLabel ?? 'Retry'}
        </Button>
      ) : null}
      {view.onCancel ? (
        <Button type="button" variant="muted" size="xs" onClick={view.onCancel}>
          {view.cancelLabel ?? 'Cancel'}
        </Button>
      ) : null}
    </div>
  )
}

// LoadingCard is the primary loading surface: a solid level-1 card, padded as
// every dashboard and settings card, with a size-8 icon box beside the title,
// one detail line, then optional progress or transfer rates, the last
// activity, the error, and retry / cancel buttons. Everything under the title
// is 12px type on the card itself, with no box inside the card. The four
// states are loading / active / synced / error.
export function LoadingCard({ view, className }: LoadingCardProps) {
  return (
    <div
      className={cn(
        'border-foreground/6 bg-background-card/30 rounded-lg border p-3.5',
        className,
      )}
    >
      <div className="flex items-start gap-3">
        <div
          className={cn(
            'flex size-8 shrink-0 items-center justify-center rounded-md',
            tileTone[view.state],
          )}
        >
          <LoadingCardIcon state={view.state} />
        </div>
        <div className="flex min-h-8 min-w-0 flex-1 flex-col justify-center">
          <div className="text-foreground text-sm leading-5 font-medium break-words">
            {view.title}
          </div>
          {view.detail ? (
            <div className="text-foreground-alt/60 mt-0.5 text-xs leading-relaxed break-words">
              {view.detail}
            </div>
          ) : null}
          <LoadingCardProgress view={view} />
          {view.lastActivity ? (
            <div className="text-foreground-alt/60 mt-2 text-xs">
              {view.lastActivity}
            </div>
          ) : null}
          {view.error ? (
            <div className="text-destructive mt-2 text-xs leading-relaxed break-words">
              {view.error}
            </div>
          ) : null}
          <LoadingCardActions view={view} />
        </div>
      </div>
    </div>
  )
}

function LoadingCardIcon({ state }: { state: LoadingState }) {
  if (state === 'error') {
    return <LuCircleAlert className="size-4" aria-hidden="true" />
  }
  if (state === 'synced') {
    return (
      <span
        className="relative flex size-4 items-center justify-center"
        aria-hidden="true"
      >
        <LuCloud className="size-3.5" />
        <LuCircleCheck className="text-brand absolute -right-1 -bottom-1 size-2.5" />
      </span>
    )
  }
  return <Spinner size="md" />
}

// RateFact is one transfer rate: a muted 12px label over its value, set in
// tabular numerals so the rate does not jitter as it updates.
function RateFact({ label, value }: { label: string; value: string }) {
  return (
    <div className="min-w-0">
      <dt className="text-foreground-alt text-xs">{label}</dt>
      <dd className="text-foreground truncate text-xs font-medium tabular-nums">
        {value}
      </dd>
    </div>
  )
}
