import { useMemo } from 'react'
import { cn } from '@s4wave/web/style/utils.js'

export type StateBadgeVariant = 'pill' | 'dot'

// StateBadgeTone is what a state asks of the reader: waiting has not started,
// active is working now, settled has ended, and failed needs attention.
export type StateBadgeTone = 'waiting' | 'active' | 'settled' | 'failed'

interface StateBadgeProps {
  state: number
  labels: Record<number, string>
  variant?: StateBadgeVariant
}

// stateTone maps a state label keyword to its tone. Complete is settled and
// not a success, because a completed Forge state holds failed results too;
// a viewer that knows the result words it as Succeeded, Failed or Canceled.
function stateTone(label: string): StateBadgeTone {
  const l = label.toLowerCase()
  if (
    l.includes('running') ||
    l.includes('checking') ||
    l.includes('canceling')
  )
    return 'active'
  if (l.includes('retry') || l.includes('fail')) return 'failed'
  if (l.includes('complete') || l.includes('succeed') || l.includes('cancel'))
    return 'settled'
  return 'waiting'
}

// PILL_TONE colors a pill from the status tokens. Only a failed state takes a
// color, so color in a list of states always marks the row to look at.
const PILL_TONE: Record<StateBadgeTone, string> = {
  waiting: 'border-foreground/10 bg-foreground/5 text-foreground-alt',
  active: 'border-foreground/15 bg-foreground/5 text-foreground',
  settled: 'border-foreground/15 bg-foreground/5 text-foreground',
  failed: 'border-destructive/30 bg-destructive/8 text-destructive',
}

const DOT_TONE: Record<StateBadgeTone, string> = {
  waiting: 'bg-foreground/30',
  active: 'bg-foreground animate-pulse motion-reduce:animate-none',
  settled: 'bg-foreground/60',
  failed: 'bg-destructive',
}

// StateBadge renders a proto enum state as a pill, or as a dot and label. Every
// pill takes the width of the longest state label with its label centered, so
// pills line up down a list. An active pill carries a pulsing dot.
export function StateBadge({
  state,
  labels,
  variant = 'pill',
}: StateBadgeProps) {
  const label = useMemo(() => labels[state] ?? 'UNKNOWN', [state, labels])
  const tone = useMemo(() => stateTone(label), [label])
  if (variant === 'dot') {
    return (
      <span className="text-foreground-alt micro-ten inline-flex items-center gap-1.5 font-semibold tracking-widest uppercase select-none">
        <span
          aria-hidden
          className={cn('size-1.5 rounded-full', DOT_TONE[tone])}
        />
        {label}
      </span>
    )
  }
  return (
    <span
      className={cn(
        'micro-ten inline-flex min-w-22 shrink-0 items-center justify-center gap-1.5 rounded-full border px-2 py-0.5 font-semibold tracking-widest uppercase select-none',
        PILL_TONE[tone],
      )}
    >
      {tone === 'active' && (
        <span
          aria-hidden
          className="size-1.5 rounded-full bg-current motion-safe:animate-pulse"
        />
      )}
      {label}
    </span>
  )
}
