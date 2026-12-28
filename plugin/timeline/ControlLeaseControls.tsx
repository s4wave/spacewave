import { LuKeyRound } from 'react-icons/lu'

import { cn } from '@s4wave/web/style/utils.js'
import { Button } from '@s4wave/web/ui/button.js'

import { isControlHolder, leaseSummary, type RunState } from './timeline-run.js'

// ControlLeaseControls displays the current control lease holder or lost-lease
// status alongside the Request control / Release control action.
export function ControlLeaseControls({
  run,
  viewerId,
  connected,
  onRequestControl,
  onReleaseControl,
  className,
}: {
  run: RunState
  viewerId: string
  connected: boolean
  onRequestControl?: () => void
  onReleaseControl?: () => void
  className?: string
}) {
  const holdsControl = isControlHolder(run, viewerId)
  const leaseText = leaseSummary(run, viewerId)
  const canRelease =
    holdsControl && (run.phase === 'stopped' || run.phase === 'estop')
  const badgeTone =
    run.lease.status === 'lost'
      ? 'border-error/40 bg-error/10 text-error'
      : holdsControl
        ? 'border-success/40 bg-success/10 text-success'
        : 'border-border text-text-muted'

  return (
    <div className={cn('flex flex-wrap items-center gap-2', className)}>
      <span
        aria-label="Control lease"
        className={cn('rounded border px-2 py-0.5 text-xs', badgeTone)}
      >
        {leaseText}
      </span>
      {connected && !holdsControl && onRequestControl && (
        <Button size="sm" variant="outline" onClick={onRequestControl}>
          <LuKeyRound />
          Request control
        </Button>
      )}
      {connected && holdsControl && onReleaseControl && (
        <Button
          size="sm"
          variant="outline"
          disabled={!canRelease}
          title={
            canRelease
              ? undefined
              : 'Stop or disarm the run before releasing control'
          }
          onClick={onReleaseControl}
        >
          Release control
        </Button>
      )}
    </div>
  )
}
