// LoadingWave is adapted from Beautiful UI's LoadingState
// (https://www.beautifului.dev/#loading-state).
// Copyright (c) 2026 Shane Levine. Licensed under the MIT License; the full
// license text is in ATTRIBUTION.md.
// SPDX-License-Identifier: MIT
import { useClock } from '@s4wave/web/hooks/useClock.js'

import { Shimmer } from '@s4wave/web/ui/Shimmer.js'

// waveDelays is each cell's delay in a 3 by 3 grid, in milliseconds: a
// chevron wavefront that reaches the middle row first. The 650ms cycle is
// shorter than the 360ms sweep plus its fade, so two fronts are in flight.
const waveDelays = Array.from({ length: 9 }, (_, i) => {
  const row = Math.floor(i / 3)
  const col = i % 3
  return (col + Math.abs(row - 1)) * 90
})

/**
 * LoadingWave is the line under long-running work: a pixel grid driving a
 * wave, a pulsing label naming the work and, given since, the time it has
 * run. The clock ticks once a second while since is set. Only the label is
 * announced, so a screen reader hears each change of work rather than every
 * tick; reduced motion freezes the grid dim and the clock still ticks.
 */
export function LoadingWave({
  label,
  since,
}: {
  label: string
  /** since is when the work started, in epoch milliseconds. */
  since?: number
}) {
  const timed = since !== undefined && !Number.isNaN(since)
  const now = useClock(1000, timed)
  return (
    <div className="flex min-h-6 min-w-0 items-center gap-2">
      <span className="grid w-4 shrink-0 place-items-center">
        <span
          aria-hidden
          className="grid grid-cols-[repeat(3,4px)] gap-[1.5px]"
        >
          {waveDelays.map((delay, i) => (
            <span
              // The grid's cells never reorder; position is their identity.
              // oxlint-disable-next-line react-doctor/no-array-index-as-key
              key={i}
              style={{ '--wave-delay': `${delay}ms` }}
              className="bg-foreground size-[4px] rounded-[1px] opacity-15 [animation-delay:var(--wave-delay)] motion-safe:animate-[pixel-on_650ms_ease-in-out_infinite]"
            />
          ))}
        </span>
      </span>
      <span role="status" className="min-w-0 truncate">
        <Shimmer active className="font-medium">
          {label}
        </Shimmer>
      </span>
      {timed ? (
        <span
          aria-hidden
          className="text-foreground-alt/62 shrink-0 font-mono text-xs tabular-nums"
        >
          {elapsed((now - since) / 1000)}
        </span>
      ) : null}
    </div>
  )
}

// elapsed renders whole seconds as the line's clock: seconds under a
// minute, then minutes and seconds, then hours and minutes.
function elapsed(seconds: number): string {
  // Pick the two largest units the duration reaches.
  const s = Math.max(0, Math.floor(seconds))
  if (s < 60) return `${s}s`
  const m = Math.floor(s / 60)
  if (m < 60) return `${m}m ${s % 60}s`
  return `${Math.floor(m / 60)}h ${m % 60}m`
}
