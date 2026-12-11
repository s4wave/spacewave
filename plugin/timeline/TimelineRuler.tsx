import type { SmpteTimebase } from '@s4wave/sdk/timeline/timeline.pb.js'
import { cn } from '@s4wave/web/style/utils.js'

import { rulerTicks } from './smpte.js'
import type { BeatView } from './timeline-model.js'

// TimelineRuler is the SMPTE timecode ruler over the lanes: a labelled mark
// at each round timecode and, with beats on, a mark at each beat whose
// downbeats carry the bar number.
export function TimelineRuler({
  timebase,
  durationNs,
  beats,
}: {
  timebase: SmpteTimebase | undefined
  durationNs: number
  beats: readonly BeatView[] | null
}) {
  const ticks = rulerTicks(timebase, durationNs)
  return (
    <div
      aria-label="Timecode ruler"
      className="border-border bg-background-secondary relative h-8 border-b select-none"
    >
      {ticks.map((tick) => (
        <span
          key={tick.at}
          className="border-foreground-alt/40 text-text-muted text-metadata absolute inset-y-0 left-(--tick-at) border-l pt-0.5 pl-1 font-mono tabular-nums"
          style={{ '--tick-at': `${tick.fraction * 100}%` }}
        >
          {tick.label}
        </span>
      ))}
      {beats?.map((beat) => (
        <span
          key={beat.atNs}
          data-beat={beat.label}
          className={cn(
            'absolute bottom-0 left-(--beat-at) w-px',
            beat.downbeat ? 'bg-brand h-3' : 'bg-foreground-alt/50 h-1.5',
          )}
          style={{
            '--beat-at': `${durationNs > 0 ? (100 * beat.atNs) / durationNs : 0}%`,
          }}
          title={beat.label}
        />
      ))}
    </div>
  )
}
