import { LuSiren } from 'react-icons/lu'

import type { Resource } from '@aptre/bldr-sdk/hooks/useResource.js'
import { resourceContent } from '@aptre/bldr-sdk/hooks/index.js'
import type { IWorldState } from '@s4wave/sdk/world/world-state.js'
import { useClock } from '@s4wave/web/hooks/useClock.js'
import { useWorldQuery } from '@s4wave/web/hooks/useWorldQuery.js'
import { ViewerNotice } from '@s4wave/web/object/ViewerNotice.js'
import { cn } from '@s4wave/web/style/utils.js'
import { Button } from '@s4wave/web/ui/button.js'

import { loadDashboardAlarms, type KeyedAlarm } from './alarm-query.js'
import { alarmStatus, chipText } from './alarm-view.js'

// clockPeriodMs is how often the strip ages its chips.
const clockPeriodMs = 15_000

// AlarmStrip shows a chip for each sounding Alarm linked to the Dashboard key,
// firing first. It takes no space while none sounds. A failed read shows its
// notice above the chips it last read, never an empty strip.
export function AlarmStrip({
  worldState,
  dashboardKey,
  onOpen,
}: {
  worldState: Resource<IWorldState>
  dashboardKey: string
  onOpen: (key: string) => void
}) {
  // Read the sounding Alarms and age their chips.
  const alarmsResource = useWorldQuery(
    worldState,
    (world, signal) => loadDashboardAlarms(world, dashboardKey, signal),
    [dashboardKey],
    { key: `dashboard-alarms:${dashboardKey}` },
  )
  const alarms = resourceContent(alarmsResource)
  const nowMs = useClock(clockPeriodMs)

  // Draw the chips below a fixed notice slot, so a failure starting or
  // clearing never remounts them.
  return (
    <>
      {alarmsResource.error && (
        <ViewerNotice
          testId="alarm-strip-failed"
          role="alert"
          tone="alert"
          actions={
            <Button variant="outline" size="xs" onClick={alarmsResource.retry}>
              Retry
            </Button>
          }
        >
          Could not load this Dashboard's Alarms:{' '}
          {alarmsResource.error.message.replace(/\.$/, '')}.
        </ViewerNotice>
      )}
      {alarms?.length ? (
        <AlarmChips alarms={alarms} nowMs={nowMs} onOpen={onOpen} />
      ) : null}
    </>
  )
}

// AlarmChips draws one chip per Alarm.
export function AlarmChips({
  alarms,
  nowMs,
  onOpen,
}: {
  alarms: readonly KeyedAlarm[]
  nowMs: number
  onOpen: (key: string) => void
}) {
  return (
    <ul
      className="border-foreground/8 viewer-inset-x flex shrink-0 flex-wrap items-center gap-1.5 border-b py-1.5"
      aria-label="Alarms"
    >
      {alarms.map(({ key, alarm }) => {
        const tone = alarmStatus(alarm, nowMs, String).tone
        return (
          <li key={key} className="max-w-full min-w-0">
            <button
              type="button"
              onClick={() => onOpen(key)}
              className={cn(
                'flex max-w-full min-w-0 items-center gap-1.5 rounded px-2 py-0.5 text-xs',
                tone === 'alert' &&
                  'bg-destructive text-destructive-foreground hover:bg-destructive/85',
                tone !== 'alert' &&
                  'bg-warning/15 text-warning hover:bg-warning/25',
              )}
            >
              <LuSiren className="size-3 shrink-0" aria-hidden />
              <span
                className="min-w-0 truncate font-medium"
                title={alarm.title || 'Alarm'}
              >
                {alarm.title || 'Alarm'}
              </span>
              <span className="shrink-0 tabular-nums">
                {chipText(alarm, nowMs)}
              </span>
            </button>
          </li>
        )
      })}
    </ul>
  )
}
