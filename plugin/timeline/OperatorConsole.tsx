import { useEffect, useRef, useState, type ReactNode } from 'react'
import {
  LuCirclePlay,
  LuFlaskConical,
  LuHand,
  LuOctagonX,
  LuPanelsTopLeft,
  LuPlay,
  LuRotateCcw,
  LuShieldCheck,
  LuShieldOff,
  LuSquare,
} from 'react-icons/lu'

import type { SmpteTimebase } from '@s4wave/sdk/timeline/timeline.pb.js'
import { cn } from '@s4wave/web/style/utils.js'
import { Button } from '@s4wave/web/ui/button.js'

import type { PlayheadClock } from './playhead-clock.js'
import { formatTimebase, formatTimecode } from './smpte.js'
import { nextStop, segmentAt, type TimelineModel } from './timeline-model.js'
import {
  operatorBanner,
  operatorPrimary,
  runTone,
  transportPresses,
  type RunState,
  type RunTone,
  type TransportPress,
} from './timeline-run.js'

// PRIMARY_SETTLE_MS is how long the primary button ignores taps after its
// action changes. A double tap on GO, or a tap that lands as the run reaches a
// gate, would otherwise press the action that replaced the one the operator
// aimed at: HOLD after GO, or RELEASE GATE after HOLD.
export const PRIMARY_SETTLE_MS = 500

// ConsolePress is how the console draws one transport press.
interface ConsolePress {
  label: string
  icon: ReactNode
}

// primaryLooks names the presses operatorPrimary offers, in show-call words.
const primaryLooks: Partial<Record<TransportPress, ConsolePress>> = {
  arm: { label: 'ARM', icon: <LuShieldCheck /> },
  play: { label: 'GO', icon: <LuPlay /> },
  go: { label: 'RELEASE GATE', icon: <LuCirclePlay /> },
  hold: { label: 'HOLD', icon: <LuHand /> },
}

// secondaryLooks names the quieter presses beside the primary one.
const secondaryLooks: Partial<Record<TransportPress, ConsolePress>> = {
  simulate: { label: 'Simulate', icon: <LuFlaskConical /> },
  disarm: { label: 'Disarm', icon: <LuShieldOff /> },
  stop: { label: 'Stop', icon: <LuSquare /> },
}

// bannerClasses fills the state banner with TimelineRun.view.ts's group
// colors, dark text on the light tones for contrast at a glance.
const bannerClasses: Record<RunTone, string> = {
  idle: 'border-border bg-background-secondary text-foreground',
  preview: 'border-violet bg-violet text-background',
  ready: 'border-warning bg-warning text-background',
  live: 'border-success bg-success text-background',
  wait: 'border-brand bg-brand text-background',
  fault: 'border-error bg-error text-background',
}

// OperatorConsole is the touch-first live-show surface of a Timeline run: a
// state banner, the SMPTE timecode, a cue card with the current segment and
// the next gate, one oversized primary press, and an E-stop that is always on
// screen. Every state and press comes from the TimelineRun.tla run through
// operatorBanner, operatorPrimary, and transportPresses, so the console and
// the editor's transport bar never disagree. The timecode and cue card follow
// the clock each display frame through refs, so a running playhead never
// renders the console. blocked names the presses the Timeline cannot take yet;
// now is the clock the primary press settles on, the browser's by default.
export function OperatorConsole({
  clock,
  run,
  model,
  timebase,
  blocked,
  onPress,
  onEditor,
  now = defaultNow,
}: {
  clock: PlayheadClock
  run: RunState
  model: TimelineModel
  timebase: SmpteTimebase | undefined
  blocked: Partial<Record<TransportPress, string>>
  onPress: (press: TransportPress) => void
  onEditor?: () => void
  now?: () => number
}) {
  const readout = useRef<HTMLSpanElement>(null)
  const segment = useRef<HTMLSpanElement>(null)
  const next = useRef<HTMLSpanElement>(null)
  const countdown = useRef<HTMLSpanElement>(null)
  const shownPrimary = useRef<TransportPress | null | undefined>(undefined)
  const settleFrom = useRef(-Infinity)
  const [clearFor, setClearFor] = useState<RunState | null>(null)

  // Write the timecode and cue card on every clock tick outside React, and
  // after each render so they match the clock and run again.
  useEffect(() => {
    const sync = () => {
      const at = clock.time()
      const cue = describeCue(model, run, at)
      writeText(readout.current, formatTimecode(timebase, at))
      writeText(segment.current, cue.segment)
      writeText(next.current, cue.next)
      writeText(countdown.current, formatTimecode(timebase, cue.inNs))
    }
    sync()
    return clock.subscribeTicks(sync)
  })

  // Derive the banner and the presses the run allows.
  const banner = operatorBanner(run)
  const tone = runTone(run)
  const allowed = transportPresses(run)
  const primary = operatorPrimary(run)
  const secondary = allowed.filter(
    (press) => press !== primary && press !== 'estop' && press !== 'clear',
  )
  const canEstop = allowed.includes('estop')
  const confirmingClear = run.phase === 'estop' && clearFor === run
  const hint = primary ? blocked[primary] : undefined

  // Start the primary press's settle time when its action changes, but not
  // on the first render, so a fresh console takes its first tap at once.
  useEffect(() => {
    const shown = shownPrimary.current
    if (shown !== undefined && shown !== primary) settleFrom.current = now()
    shownPrimary.current = primary
  }, [primary, now])

  // Press the primary action unless it changed under the operator's finger.
  const pressPrimary = (press: TransportPress) => {
    if (now() - settleFrom.current < PRIMARY_SETTLE_MS) return
    onPress(press)
  }

  return (
    <div
      aria-label="Operator console"
      className="bg-background flex h-full min-h-0 w-full flex-col gap-3 overflow-y-auto p-3 sm:grid sm:grid-cols-2 sm:gap-4 sm:p-4"
      data-phase={run.phase}
      data-cue={banner.cue}
    >
      <section className="flex min-w-0 flex-col gap-3">
        <div className="flex items-center justify-between gap-2">
          <span className="text-foreground-alt truncate text-sm">
            Operator console
          </span>
          {onEditor && (
            <Button size="sm" variant="ghost" onClick={onEditor}>
              <LuPanelsTopLeft />
              Editor
            </Button>
          )}
        </div>

        <div
          role="status"
          aria-live={tone === 'fault' ? 'assertive' : 'polite'}
          aria-atomic="true"
          className={cn(
            'flex flex-col gap-1 rounded-lg border-2 px-4 py-4',
            bannerClasses[tone],
          )}
          data-tone={tone}
        >
          <span className="text-3xl font-bold tracking-wide sm:text-4xl">
            {banner.title}
          </span>
          <span className="text-sm font-medium opacity-80">
            {banner.detail}
          </span>
        </div>

        <span
          ref={readout}
          aria-label="Timecode"
          className="text-foreground font-mono text-5xl tabular-nums sm:text-6xl"
          title={formatTimebase(timebase)}
        />

        <dl
          aria-label="Cue"
          className="border-border bg-background-secondary flex flex-col gap-1 rounded-lg border px-4 py-3 text-sm"
        >
          <div className="flex min-w-0 gap-3">
            <dt className="text-text-muted w-10 shrink-0">Now</dt>
            <dd
              ref={segment}
              aria-label="Current segment"
              className="truncate"
            />
          </div>
          <div className="flex min-w-0 gap-3">
            <dt className="text-text-muted w-10 shrink-0">Next</dt>
            <dd ref={next} aria-label="Next gate" className="truncate" />
          </div>
          <div className="flex min-w-0 gap-3">
            <dt className="text-text-muted w-10 shrink-0">In</dt>
            <dd
              ref={countdown}
              aria-label="Time to next gate"
              className="font-mono tabular-nums"
            />
          </div>
        </dl>
      </section>

      <section className="mt-auto flex min-w-0 flex-col gap-3 sm:mt-0 sm:justify-end">
        {primary && (
          <Button
            size="lg"
            variant={primary === 'hold' ? 'outline' : 'default'}
            disabled={!!hint}
            title={hint}
            className="h-24 w-full touch-manipulation"
            onClick={() => pressPrimary(primary)}
          >
            {primaryLooks[primary]?.icon}
            <span className="text-2xl font-bold">
              {primaryLooks[primary]?.label}
            </span>
          </Button>
        )}
        {hint && <span className="text-text-muted text-sm">{hint}</span>}

        {run.phase === 'estop' && !confirmingClear && (
          <Button
            size="lg"
            variant="outline"
            className="h-16 w-full touch-manipulation"
            onClick={() => setClearFor(run)}
          >
            <LuRotateCcw />
            <span className="text-lg">Clear E-STOP</span>
          </Button>
        )}
        {confirmingClear && (
          <dialog
            open
            aria-label="Confirm clear E-STOP"
            className="border-error bg-error-bg text-foreground static m-0 flex w-full flex-col gap-3 rounded-lg border-2 p-4"
          >
            <p className="text-foreground text-sm">
              Clear only when every actuator reports safe. The run returns to
              STANDBY and must be armed again.
            </p>
            <div className="grid grid-cols-2 gap-3">
              <Button
                size="lg"
                variant="outline"
                className="h-14 touch-manipulation"
                onClick={() => setClearFor(null)}
              >
                Cancel
              </Button>
              <Button
                size="lg"
                variant="destructive"
                className="h-14 touch-manipulation"
                onClick={() => onPress('clear')}
              >
                Confirm clear
              </Button>
            </div>
          </dialog>
        )}

        {secondary.length > 0 && (
          <div className="grid auto-cols-fr grid-flow-col gap-3">
            {secondary.map((press) => (
              <Button
                key={press}
                size="lg"
                variant="outline"
                disabled={!!blocked[press]}
                title={blocked[press]}
                className="h-14 touch-manipulation"
                onClick={() => onPress(press)}
              >
                {secondaryLooks[press]?.icon}
                {secondaryLooks[press]?.label}
              </Button>
            ))}
          </div>
        )}

        <Button
          size="lg"
          variant="destructive"
          disabled={!canEstop}
          title={canEstop ? undefined : 'No hardware armed'}
          className="h-20 w-full touch-manipulation"
          onClick={() => onPress('estop')}
        >
          <LuOctagonX />
          <span className="text-2xl font-bold tracking-wide">E-STOP</span>
        </Button>
      </section>
    </div>
  )
}

// Cue is the cue card's text at one playhead position.
interface Cue {
  segment: string
  next: string
  inNs: number
}

// describeCue names the segment at atNs, the next gate the run stops at, and
// the time left until it. A run waiting at a gate looks past that gate.
function describeCue(model: TimelineModel, run: RunState, atNs: number): Cue {
  // Name the playing segment, or the gap the playhead sits in.
  const current = segmentAt(model, atNs)
  const segmentName =
    current?.name ||
    (model.segments.length ? 'Between segments' : 'No segments')

  // Find the next stop past any gate the run waits at.
  const released = run.gate?.segmentId
    ? [...run.released, run.gate.segmentId]
    : run.released
  const stop = nextStop(model, released, atNs)
  return {
    segment: segmentName,
    next: stop.gate ? stop.gate.label : 'End of show',
    inNs: Math.max(0, stop.atNs - atNs),
  }
}

// writeText sets an element's text when it differs, so a steady value costs
// no DOM write per frame.
function writeText(element: HTMLElement | null, text: string) {
  if (element && element.textContent !== text) element.textContent = text
}

// defaultNow reads the browser's monotonic clock in milliseconds.
function defaultNow(): number {
  return performance.now()
}
