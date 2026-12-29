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

import { ControlLeaseControls } from './ControlLeaseControls.js'
import type { PlayheadClock } from './playhead-clock.js'
import { formatTimebase, formatTimecode } from './smpte.js'
import {
  canCheckReadiness,
  outputsSummary,
  runLabel,
  runTone,
  transportPresses,
  type RunState,
  type RunTone,
  type TransportPress,
} from './timeline-run.js'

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

// TransportNotices renders unknown-output, refusal, E-stop, or disabled hints.
function TransportNotices({
  run,
  canCheckReadiness,
  onCheckReadiness,
  notice,
  hint,
}: {
  run: RunState
  canCheckReadiness: boolean
  onCheckReadiness?: () => void
  notice?: string | null
  hint?: string
}) {
  const unknownOutputs = outputsSummary(run)
  return (
    <>
      {unknownOutputs && (
        <span aria-label="Output status" className="text-error text-xs">
          {unknownOutputs}
        </span>
      )}
      {canCheckReadiness && onCheckReadiness && (
        <Button size="sm" variant="outline" onClick={onCheckReadiness}>
          Check readiness
        </Button>
      )}
      {notice && (
        <span role="alert" className="text-error text-xs">
          {notice}
        </span>
      )}
      {run.phase === 'estop' && run.estopReason && (
        <span className="text-error text-xs">{run.estopReason}</span>
      )}
      {!notice && !unknownOutputs && hint && (
        <span className="text-text-muted text-xs">{hint}</span>
      )}
    </>
  )
}

// ViewToggles renders the Beats, Scene split, and Console switches.
function ViewToggles({
  beats,
  onBeats,
  scene,
  onScene,
  onConsole,
}: {
  beats: boolean | null
  onBeats: () => void
  scene: boolean | null
  onScene: () => void
  onConsole?: () => void
}) {
  return (
    <div className="flex items-center gap-1">
      {beats !== null && (
        <Button
          size="sm"
          variant={beats ? 'secondary' : 'ghost'}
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
          variant={scene ? 'secondary' : 'ghost'}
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

// TransportBar is the top of the Timeline viewer: the playhead's SMPTE
// timecode, the service-owned run's phase, the control lease holder and
// request/release button, the presses that phase allows, any unknown-output or
// refusal notice, and the view toggles. The timecode follows the clock each
// display frame through a ref, so a running playhead never renders the bar.
export function TransportBar({
  clock,
  run,
  viewerId,
  connected,
  notice,
  timebase,
  blocked,
  onPress,
  onRequestControl,
  onReleaseControl,
  onCheckReadiness,
  beats,
  onBeats,
  scene,
  onScene,
  onConsole,
  durationNs,
  onSetLoop,
}: {
  clock: PlayheadClock
  run: RunState
  viewerId: string
  connected: boolean
  notice?: string | null
  timebase: SmpteTimebase | undefined
  blocked: Partial<Record<TransportPress, string>>
  onPress: (press: TransportPress) => void
  onRequestControl?: () => void
  onReleaseControl?: () => void
  onCheckReadiness?: () => void
  beats: boolean | null
  onBeats: () => void
  scene: boolean | null
  onScene: () => void
  onConsole?: () => void
  durationNs?: bigint
  onSetLoop?: (enabled: boolean, startNs: bigint, endNs: bigint) => void
}) {
  const readout = useRef<HTMLSpanElement>(null)
  const presses = transportPresses(run)
  const firstHint = presses.map((p) => blocked[p]).find(Boolean)
  const readinessAction = canCheckReadiness(run, viewerId, connected)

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
      <ControlLeaseControls
        run={run}
        viewerId={viewerId}
        connected={connected}
        onRequestControl={onRequestControl}
        onReleaseControl={onReleaseControl}
      />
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
      <TransportNotices
        run={run}
        canCheckReadiness={readinessAction}
        onCheckReadiness={onCheckReadiness}
        notice={notice}
        hint={firstHint}
      />
      {onSetLoop && (
        <Button
          size="sm"
          variant={run.loopEnabled ? 'default' : 'outline'}
          data-testid="loop-toggle"
          aria-pressed={run.loopEnabled}
          disabled={!connected || (durationNs ?? 0n) <= 0n}
          onClick={() => {
            const start = run.loopEndNs > run.loopStartNs ? run.loopStartNs : 0n
            const end =
              run.loopEndNs > run.loopStartNs
                ? run.loopEndNs
                : (durationNs ?? 0n)
            onSetLoop(!run.loopEnabled, start, end)
          }}
        >
          Loop
        </Button>
      )}
      <ViewToggles
        beats={beats}
        onBeats={onBeats}
        scene={scene}
        onScene={onScene}
        onConsole={onConsole}
      />
    </div>
  )
}
