import type { ReactNode } from 'react'
import { LuListChecks, LuSiren } from 'react-icons/lu'

import type { Alarm, AlarmOption } from '@s4wave/sdk/alarm/alarm.pb.js'
import { cn } from '@s4wave/web/style/utils.js'
import { Button } from '@s4wave/web/ui/button.js'
import { ViewerBar } from '@s4wave/web/object/ViewerBar.js'
import {
  ViewerNotice,
  ViewerSectionHeading,
} from '@s4wave/web/object/ViewerNotice.js'

import { alarmStatus, holdText, type AlarmTone } from './alarm-view.js'

export interface AlarmViewProps {
  alarm: Alarm
  nowMs: number
  // who returns the member name for a peer ID.
  who: (peerId: string) => string
  // canAcknowledge is set for a writer while the World is live.
  canAcknowledge: boolean
  saving: boolean
  // ackError is why the last acknowledgement failed.
  ackError: string | null
  onAcknowledge: () => void
  // notice is drawn under the bar, such as a failed read over a kept Alarm.
  notice?: ReactNode
}

// AlarmView shows an Alarm: its state, the condition, the actions that would
// change the condition, and a writer's Acknowledge. A failed check or a failed
// acknowledgement reads as a notice under the bar, in the failure's own words
// after a plain lead-in.
export function AlarmView({
  alarm,
  nowMs,
  who,
  canAcknowledge,
  saving,
  ackError,
  onAcknowledge,
  notice,
}: AlarmViewProps) {
  const status = alarmStatus(alarm, nowMs, who)
  const firing = status.word === 'Firing'
  return (
    <div className="bg-background-primary flex h-full w-full flex-col">
      <ViewerBar
        icon={
          <LuSiren
            className={
              status.tone === 'alert'
                ? 'text-destructive'
                : 'text-foreground-alt'
            }
          />
        }
        title={alarm.title || 'Alarm'}
        tone={status.tone === 'alert' ? 'alert' : undefined}
        state={<AlarmBadge word={status.word} tone={status.tone} />}
      />
      {notice}
      {alarm.error ? (
        <ViewerNotice testId="alarm-check-failed" role="status" tone="warning">
          Could not check this Alarm's condition, so its state may be out of
          date: {alarm.error.replace(/\.$/, '')}.
        </ViewerNotice>
      ) : null}
      {ackError ? (
        <ViewerNotice
          testId="alarm-ack-failed"
          role={firing ? 'alert' : 'status'}
          tone={firing ? 'alert' : 'neutral'}
        >
          {ackError}
        </ViewerNotice>
      ) : null}

      <div className="viewer-inset min-h-0 flex-1 space-y-4 overflow-auto">
        <div className="max-w-prose space-y-1 break-words">
          <p className="text-foreground text-sm">{status.line}</p>
          {alarm.summary ? (
            <p className="text-foreground-alt text-sm">{alarm.summary}</p>
          ) : null}
          {!status.sounding ? (
            <p className="text-foreground-alt text-xs">{holdText(alarm)}</p>
          ) : null}
        </div>

        {firing && canAcknowledge ? (
          <AckRow
            saving={saving}
            failed={ackError !== null}
            onAcknowledge={onAcknowledge}
          />
        ) : null}

        {status.sounding ? (
          <AlarmOptions options={alarm.options ?? []} />
        ) : null}
      </div>
    </div>
  )
}

// AckRow is a writer's Acknowledge while the Alarm fires. After a failed
// acknowledgement the press offers to try again; the notice says why.
function AckRow({
  saving,
  failed,
  onAcknowledge,
}: Pick<AlarmViewProps, 'saving' | 'onAcknowledge'> & { failed: boolean }) {
  let label = 'Acknowledge'
  if (saving) label = 'Acknowledging…'
  else if (failed) label = 'Try again'
  return (
    <div className="flex flex-wrap items-center gap-x-3 gap-y-1">
      <Button size="sm" disabled={saving} onClick={onAcknowledge}>
        {label}
      </Button>
    </div>
  )
}

// AlarmOptions lists the actions that would change the condition, the
// recommended one first and marked.
function AlarmOptions({ options }: { options: readonly AlarmOption[] }) {
  if (options.length === 0) return null
  const sorted = [...options].sort(
    (a, b) => Number(b.recommended ?? false) - Number(a.recommended ?? false),
  )
  return (
    <section className="max-w-xl">
      <ViewerSectionHeading
        icon={<LuListChecks />}
        count={sorted.length}
        inset="none"
        ruled={false}
      >
        What you can do
      </ViewerSectionHeading>
      <ul className="space-y-1.5">
        {sorted.map((o) => (
          <li
            key={o.label}
            className={cn(
              'min-w-0 rounded border px-3 py-2 text-sm break-words',
              o.recommended
                ? 'border-foreground/20 bg-foreground/5'
                : 'border-foreground/8',
            )}
          >
            <div className="text-foreground flex flex-wrap items-center gap-x-2 gap-y-0.5">
              <span className="min-w-0">{o.label}</span>
              {o.recommended ? (
                <span className="text-metadata text-foreground-alt shrink-0">
                  Recommended
                </span>
              ) : null}
            </div>
            {o.description ? (
              <div className="text-foreground-alt text-xs break-words">
                {o.description}
              </div>
            ) : null}
          </li>
        ))}
      </ul>
    </section>
  )
}

// AlarmBadge labels an Alarm's state with its word and a status color.
export function AlarmBadge({
  word,
  tone,
  className,
}: {
  word: string
  tone: AlarmTone
  className?: string
}) {
  return (
    <span
      // text-metadata stays outside cn, which reads it as a color.
      className={`text-metadata ${cn(
        'shrink-0 rounded px-1.5 py-px font-medium whitespace-nowrap',
        tone === 'alert' && 'bg-destructive/15 text-destructive',
        tone === 'holding' && 'bg-warning/15 text-warning',
        tone === 'quiet' && 'bg-foreground/8 text-foreground-alt',
        className,
      )}`}
    >
      {word}
    </span>
  )
}
