import { useEffect, useRef } from 'react'
import { LuFlag } from 'react-icons/lu'

import type { SmpteTimebase } from '@s4wave/sdk/timeline/timeline.pb.js'
import { cn } from '@s4wave/web/style/utils.js'

import type { PlayheadClock } from './playhead-clock.js'
import { formatTimecode } from './smpte.js'
import {
  LANE_LABELS,
  type LaneKind,
  type TimelineModel,
} from './timeline-model.js'
import { TimelineRuler } from './TimelineRuler.js'

// clipClasses colors a clip block by its lane kind.
const clipClasses: Record<LaneKind, string> = {
  audio: 'border-success/50 bg-success/15 text-success',
  spatial: 'border-violet/50 bg-violet/15 text-violet',
  control: 'border-warning/50 bg-warning/15 text-warning',
  signal: 'border-brand/50 bg-brand/15 text-brand',
}

// TrackLanes draws a Timeline's body: the ruler, the segment band with its
// operator gates, one lane per track with its clips, the beat grid, and the
// playhead across all of them. The playhead follows the clock each display
// frame through a CSS variable set on a ref, so a running playhead never
// renders the lanes.
export function TrackLanes({
  model,
  timebase,
  clock,
  beats,
}: {
  model: TimelineModel
  timebase: SmpteTimebase | undefined
  clock: PlayheadClock
  beats: boolean
}) {
  const body = useRef<HTMLDivElement>(null)
  const span = model.durationNs
  const at = (ns: number) => `${span > 0 ? (100 * ns) / span : 0}%`
  const shownBeats = beats ? model.beats : null

  // Move the playhead on every clock tick outside React, and after each
  // render so it matches the clock again.
  useEffect(() => {
    const sync = () => {
      const t = clock.time()
      body.current?.style.setProperty(
        '--playhead',
        `${span > 0 ? Math.min(100, (100 * t) / span) : 0}%`,
      )
    }
    sync()
    return clock.subscribeTicks(sync)
  })

  return (
    <div className="flex min-h-0 flex-1 overflow-auto text-xs">
      <div className="border-border bg-background-secondary sticky left-0 z-30 w-32 shrink-0 border-r">
        <div className="border-border h-8 border-b" />
        <div className="border-border text-text-muted flex h-7 items-center border-b px-2">
          Segments
        </div>
        {model.lanes.map((lane) => (
          <div
            key={lane.id}
            className={cn(
              'border-border flex h-10 flex-col justify-center border-b px-2',
              lane.muted && 'opacity-50',
            )}
          >
            <span className="text-foreground truncate">{lane.name}</span>
            <span className="text-text-muted">
              {LANE_LABELS[lane.kind]}
              {lane.muted ? ' · muted' : ''}
            </span>
          </div>
        ))}
      </div>
      <div ref={body} className="relative min-w-lg flex-1">
        <TimelineRuler
          timebase={timebase}
          durationNs={span}
          beats={shownBeats}
        />
        <div
          aria-label="Segments"
          className="border-border relative h-7 border-b"
        >
          {model.segments.map((segment) => (
            <div
              key={segment.id}
              data-segment={segment.id}
              className="border-foreground-alt/30 bg-background-deep text-foreground-alt absolute inset-y-1 left-(--seg-from) w-(--seg-width) truncate rounded border px-1 leading-5"
              style={{
                '--seg-from': at(segment.startNs),
                '--seg-width': at(segment.durationNs),
              }}
              title={segment.name}
            >
              {segment.name}
            </div>
          ))}
          {model.gates.map((gate) => (
            <span
              key={gate.segmentId}
              data-gate={gate.segmentId}
              className="text-brand absolute inset-y-0 left-(--gate-at) z-10 flex -translate-x-1/2 items-center"
              style={{ '--gate-at': at(gate.atNs) }}
              title={`${gate.label} at ${formatTimecode(timebase, gate.atNs)}`}
            >
              <LuFlag aria-label={`Gate: ${gate.label}`} />
            </span>
          ))}
        </div>
        {model.lanes.map((lane) => (
          <div
            key={lane.id}
            data-lane={lane.kind}
            className={cn(
              'border-border relative h-10 border-b',
              lane.muted && 'opacity-50',
            )}
          >
            {lane.clips.map((clip) => (
              <div
                key={clip.id}
                data-clip={clip.id}
                className={cn(
                  'absolute inset-y-1 left-(--clip-from) w-(--clip-width) min-w-1 overflow-hidden rounded border px-1',
                  clipClasses[lane.kind],
                )}
                style={{
                  '--clip-from': at(clip.startNs),
                  '--clip-width': at(clip.durationNs),
                }}
                title={`${clip.name}: ${clip.detail}`}
              >
                <div className="truncate font-medium">{clip.name}</div>
                <div className="truncate opacity-80">{clip.detail}</div>
              </div>
            ))}
          </div>
        ))}
        {model.lanes.length === 0 && (
          <div className="text-text-muted p-3">
            This Timeline has no tracks.
          </div>
        )}
        {shownBeats?.map((beat) =>
          beat.downbeat ? (
            <span
              key={beat.atNs}
              aria-hidden
              className="bg-brand/15 pointer-events-none absolute top-8 bottom-0 left-(--beat-at) w-px"
              style={{ '--beat-at': at(beat.atNs) }}
            />
          ) : null,
        )}
        <span
          aria-hidden
          data-playhead
          className="bg-foreground pointer-events-none absolute inset-y-0 left-(--playhead) z-20 w-px"
        />
      </div>
    </div>
  )
}
