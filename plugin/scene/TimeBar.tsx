import { useEffect, useRef } from 'react'

import { HISTORY_MS, type SceneHistory } from './pose-history.js'
import type { Clock, SceneClock } from './scene-clock.js'

// TimeBar moves the Scene's clock over the last hour of stored history: the
// bar draws the stretches the recorders stored, a drag or a key scrubs to a
// time, and the buttons the clock's state allows play, pause, or return to
// live poses. Pointing at the bar or focusing it first asks for the history,
// so a Scene nobody scrubs reads none.
export function TimeBar({
  clock,
  state,
  history,
  onWant,
}: {
  clock: SceneClock
  state: Clock
  history: SceneHistory
  onWant: () => void
}) {
  const input = useRef<HTMLInputElement>(null)
  const label = useRef<HTMLSpanElement>(null)
  const status = history.state()
  const to = history.through()
  const from = to - HISTORY_MS

  // Playback moves the thumb and the time each display frame, outside
  // React, and each render puts them back where the clock is.
  useEffect(() => {
    const sync = () => {
      const t = clock.time()
      if (input.current) input.current.value = String(t ?? to)
      if (label.current) label.current.textContent = timeLabel(t)
    }
    sync()
    return clock.subscribeTicks(sync)
  })

  let note: string | undefined
  if (status === 'idle') note = 'History'
  else if (status === 'loading') note = 'Loading history'
  else if (typeof status === 'object') {
    note = `History unavailable: ${status.failed}`
  } else if (to === 0) note = 'Nothing recorded in the last hour'
  const ready = note === undefined
  const t = clock.time()
  const width = Math.max(to - from, 1)

  return (
    <div
      className="flex items-center gap-2 text-sm"
      data-clock={state.kind}
      data-history={typeof status === 'object' ? 'failed' : status}
      onPointerEnter={onWant}
      onFocus={onWant}
    >
      {ready ? (
        <span className="relative h-6 flex-1">
          <span
            aria-hidden
            className="bg-background-secondary absolute inset-x-0 top-2.5 h-1 rounded"
          >
            {history.spans().map((span) => (
              <span
                key={span.from}
                className="bg-foreground-alt absolute inset-y-0 left-(--span-from) w-(--span-width) rounded"
                style={{
                  '--span-from': `${(100 * (Math.max(span.from, from) - from)) / width}%`,
                  '--span-width': `${(100 * (Math.min(span.to, to) - Math.max(span.from, from))) / width}%`,
                }}
              />
            ))}
          </span>
          <input
            ref={input}
            type="range"
            aria-label="Time"
            className="absolute inset-0 w-full opacity-70"
            min={from}
            max={to}
            step={100}
            defaultValue={t ?? to}
            onChange={(e) =>
              clock.dispatch({ kind: 'scrub', at: Number(e.target.value) })
            }
          />
        </span>
      ) : (
        <button type="button" className="underline" onClick={onWant}>
          {note}
        </button>
      )}
      <span ref={label} className="text-foreground-alt tabular-nums">
        {timeLabel(t)}
      </span>
      {ready && state.kind === 'paused' ? (
        <button
          type="button"
          className="underline"
          onClick={() => clock.dispatch({ kind: 'play', at: t ?? to })}
        >
          Play
        </button>
      ) : null}
      {state.kind === 'playing' ? (
        <button
          type="button"
          className="underline"
          onClick={() => clock.dispatch({ kind: 'pause' })}
        >
          Pause
        </button>
      ) : null}
      {state.kind !== 'live' ? (
        <button
          type="button"
          className="underline"
          onClick={() => clock.dispatch({ kind: 'live' })}
        >
          Live
        </button>
      ) : null}
    </div>
  )
}

// timeLabel is the shown time as a local clock time, or Live.
function timeLabel(t: number | undefined): string {
  return t === undefined ? 'Live' : new Date(t).toLocaleTimeString()
}
