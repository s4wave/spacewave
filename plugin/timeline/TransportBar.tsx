import { useEffect, useRef, type ReactNode } from 'react'
import {
  LuCirclePlay,
  LuColumns2,
  LuFlaskConical,
  LuHand,
  LuMonitorSmartphone,
  LuMusic,
  LuOctagonX,
  LuPlay,
  LuRotateCcw,
  LuShieldCheck,
  LuShieldOff,
  LuSquare,
} from 'react-icons/lu'

import type { SmpteTimebase } from '@s4wave/sdk/timeline/timeline.pb.js'
import { cn } from '@s4wave/web/style/utils.js'
import { Button, type ButtonVariant } from '@s4wave/web/ui/button.js'

import { formatTimebase, formatTimecode } from './smpte.js'
import {
  runLabel,
  runTone,
  transportPresses,
  type RunState,
  type RunTone,
  type TransportPress,
} from './timeline-run.js'
import type { PlayheadClock } from './playhead-clock.js'

// PressLook is how the bar draws one transport press.
interface PressLook {
  label: string
  icon: ReactNode
  variant: ButtonVariant
}

// pressLooks gives every transport press its label, icon, and weight. GO and
// E-stop stand out; the rest are quiet outlines.
const pressLooks: Record<TransportPress, PressLook> = {
  simulate: { label: 'Simulate', icon: <LuFlaskConical />, variant: 'outline' },
  arm: { label: 'Arm', icon: <LuShieldCheck />, variant: 'outline' },
  disarm: { label: 'Disarm', icon: <LuShieldOff />, variant: 'outline' },
  play: { label: 'Play', icon: <LuPlay />, variant: 'default' },
  hold: { label: 'Hold', icon: <LuHand />, variant: 'outline' },
  go: { label: 'GO', icon: <LuCirclePlay />, variant: 'default' },
  stop: { label: 'Stop', icon: <LuSquare />, variant: 'outline' },
  estop: { label: 'E-stop', icon: <LuOctagonX />, variant: 'destructive' },
  clear: { label: 'Clear E-stop', icon: <LuRotateCcw />, variant: 'outline' },
}

// toneClasses colors the phase badge with TimelineRun.view.ts's groups.
const toneClasses: Record<RunTone, string> = {
  idle: 'border-border text-foreground-alt',
  preview: 'border-violet/40 bg-violet/10 text-violet',
  ready: 'border-warning/40 bg-warning/10 text-warning',
  live: 'border-success/40 bg-success/10 text-success',
  wait: 'border-brand/40 bg-brand/10 text-brand',
  fault: 'border-error/40 bg-error/10 text-error',
}

// TransportBar is the top of the Timeline viewer: the playhead's SMPTE
// timecode, the run's phase, the presses that phase allows, the Beats and
// Scene toggles, and the switch to the Operator Console. The timecode follows the clock each display frame
// through a ref, so a running playhead never renders the bar. blocked names
// the shown presses the Timeline cannot take yet, with the reason as a hint.
export function TransportBar({
  clock,
  run,
  timebase,
  blocked,
  onPress,
  beats,
  onBeats,
  scene,
  onScene,
  onConsole,
}: {
  clock: PlayheadClock
  run: RunState
  timebase: SmpteTimebase | undefined
  blocked: Partial<Record<TransportPress, string>>
  onPress: (press: TransportPress) => void
  beats: boolean | null
  onBeats: () => void
  scene: boolean | null
  onScene: () => void
  onConsole?: () => void
}) {
  const readout = useRef<HTMLSpanElement>(null)
  const presses = transportPresses(run)
  const hints = presses.flatMap((press) => blocked[press] ?? [])

  // Write the timecode on every clock tick outside React, and after each
  // render so it matches the clock again.
  useEffect(() => {
    const sync = () => {
      if (readout.current) {
        readout.current.textContent = formatTimecode(timebase, clock.time())
      }
    }
    sync()
    return clock.subscribeTicks(sync)
  })

  return (
    <div
      className="border-border bg-background-secondary flex flex-wrap items-center gap-2 border-b px-3 py-2"
      data-phase={run.phase}
    >
      <span
        ref={readout}
        aria-label="Timecode"
        className="text-foreground w-28 font-mono text-base tabular-nums"
        title={formatTimebase(timebase)}
      />
      <span
        role="status"
        className={cn(
          'rounded border px-2 py-0.5 text-xs font-medium',
          toneClasses[runTone(run)],
        )}
        data-tone={runTone(run)}
      >
        {runLabel(run)}
      </span>
      <div className="flex flex-1 flex-wrap items-center gap-1.5">
        {presses.map((press) => {
          const look = pressLooks[press]
          return (
            <Button
              key={press}
              size="sm"
              variant={look.variant}
              disabled={!!blocked[press]}
              title={blocked[press]}
              className={cn(press === 'estop' && 'ml-auto')}
              onClick={() => onPress(press)}
            >
              {look.icon}
              {look.label}
            </Button>
          )
        })}
      </div>
      {run.phase === 'estop' && run.estopReason && (
        <span className="text-error text-xs">{run.estopReason}</span>
      )}
      {hints.length > 0 && (
        <span className="text-text-muted text-xs">{hints[0]}</span>
      )}
      {beats !== null && (
        <Button
          size="sm"
          variant={beats ? 'selectedBrand' : 'ghost'}
          aria-pressed={beats}
          onClick={onBeats}
        >
          <LuMusic />
          Beats
        </Button>
      )}
      {scene !== null && (
        <Button
          size="sm"
          variant={scene ? 'selectedBrand' : 'ghost'}
          aria-pressed={scene}
          onClick={onScene}
        >
          <LuColumns2 />
          Scene
        </Button>
      )}
      {onConsole && (
        <Button size="sm" variant="ghost" onClick={onConsole}>
          <LuMonitorSmartphone />
          Console
        </Button>
      )}
    </div>
  )
}
