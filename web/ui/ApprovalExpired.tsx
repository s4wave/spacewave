// Adapted from Beautiful UI's ApprovalExpired
// (https://www.beautifului.dev/#approval-expired).
// Copyright (c) 2026 Shane Levine. Licensed under the MIT License; the full
// license text is in ATTRIBUTION.md.
// SPDX-License-Identifier: MIT
import type { KeyboardEvent, ReactNode } from 'react'
import { LuCheck, LuClock, LuCornerDownLeft, LuX } from 'react-icons/lu'

import { useClock } from '@s4wave/web/hooks/useClock.js'
import { cn } from '@s4wave/web/style/utils.js'

import { Press } from '@s4wave/web/ui/Press.js'
import { Shimmer } from '@s4wave/web/ui/Shimmer.js'

/**
 * ApprovalStatus is where an ask stands. waiting takes an answer; sending
 * carries one; expired, timedout and failed lapsed without one landing;
 * approved and declined are answered.
 */
export type ApprovalStatus =
  | 'waiting'
  | 'sending'
  | 'expired'
  | 'timedout'
  | 'failed'
  | 'approved'
  | 'declined'

/** ApprovalLapse is what became of a lapsed ask, said on its strip. */
export type ApprovalLapse = { label?: string; text: string }

/** ApprovalAction is one press the card offers. */
export type ApprovalAction = {
  label: string
  icon?: ReactNode
  onClick: () => void
}

type Lapsed = 'expired' | 'timedout' | 'failed'

// strips names the strip's default label and tint for each lapsed status
// and for the why an open ask shows.
const strips: Record<Lapsed | 'why', { label: string; tone: string }> = {
  why: { label: 'Why', tone: 'bg-foreground/6 text-foreground-alt' },
  expired: { label: 'Expired', tone: 'bg-warning/10 text-warning' },
  timedout: {
    label: 'Timed out',
    tone: 'bg-foreground/10 text-foreground-alt',
  },
  failed: { label: 'Failed', tone: 'bg-error-bg text-error' },
}

// URGENT_MS is how near its deadline an ask's countdown turns warm.
const URGENT_MS = 5_000

/**
 * ApprovalExpired is an ask that never ends as a dead button. While open it
 * shows why it asks, its countdown and Decline and Approve; Enter approves
 * and Escape declines from anywhere in the card. Once it lapses the card
 * stays as it was, the strip behind its top edge takes the lapse's tint and
 * says what became of it, and the footer offers the ways on, such as Ask
 * again, Resume or Retry. Answered, it folds to one line with Undo.
 *
 * The caller owns status: the card reports presses and never moves itself,
 * so an ask that expires on a server shows the server's word.
 */
export function ApprovalExpired({
  title,
  detail,
  icon,
  status,
  why,
  lapse,
  deadline,
  note,
  answered,
  onApprove,
  onDecline,
  onUndo,
  actions,
}: {
  title: string
  detail?: ReactNode
  icon?: ReactNode
  status: ApprovalStatus
  /** why is the open ask's reason, on its strip. */
  why?: string
  /** lapse says what became of a lapsed ask. */
  lapse?: ApprovalLapse
  /** deadline is when an open ask expires, in epoch milliseconds. */
  deadline?: number
  /** note is the footer's line once lapsed, such as when it was asked. */
  note?: ReactNode
  /** answered is the folded line's sentence once approved or declined. */
  answered?: string
  onApprove?: () => void
  onDecline?: () => void
  onUndo?: () => void
  /** actions are the ways on from a lapsed ask, the first one primary. */
  actions?: ApprovalAction[]
}) {
  // An answered ask folds to one line, with Undo when the caller allows it.
  if (status === 'approved' || status === 'declined') {
    return (
      <Folded approved={status === 'approved'} text={answered ?? title}>
        {onUndo ? (
          <Press label="Undo" showLabel="always" onClick={onUndo} />
        ) : null}
      </Folded>
    )
  }

  // A lapsed ask shows its lapse on the strip; an open one shows its why.
  const lapsed = status !== 'waiting' && status !== 'sending'
  const strip = strips[lapsed ? status : 'why']
  const stripText = lapsed ? lapse?.text : why
  const open = status === 'waiting'

  // onKeyDown answers an open ask from the keyboard: Enter approves unless
  // focus is on another button, and Escape declines.
  const onKeyDown = (e: KeyboardEvent<HTMLDivElement>) => {
    if (!open) return
    const onButton = e.target instanceof HTMLButtonElement
    if (e.key === 'Enter' && !onButton && onApprove) {
      e.preventDefault()
      onApprove()
    } else if (e.key === 'Escape' && onDecline) {
      e.preventDefault()
      onDecline()
    }
  }

  return (
    <div className="motion-safe:animate-in fade-in-0 flex min-w-0 flex-col">
      {stripText ? (
        <Strip
          lapsed={lapsed}
          label={(lapsed && lapse?.label) || strip.label}
          tone={strip.tone}
          text={stripText}
        />
      ) : null}

      <div
        role="group"
        aria-label={title}
        tabIndex={open ? 0 : undefined}
        aria-keyshortcuts={open ? 'Enter Escape' : undefined}
        onKeyDown={onKeyDown}
        className="bg-popover border-popover-border text-popover-foreground focus-visible:outline-brand relative min-w-0 rounded-lg border focus-visible:outline-2"
      >
        <Heading icon={icon} title={title} detail={detail} />

        <div
          aria-live="polite"
          className="flex min-h-10 min-w-0 items-center justify-between gap-2 px-3 pb-2"
        >
          <div className="text-foreground-alt/72 min-w-0 truncate text-xs">
            {lapsed ? (
              note
            ) : (
              <Pending sending={status === 'sending'} deadline={deadline} />
            )}
          </div>
          <div className="flex shrink-0 items-center gap-1.5">
            {lapsed ? (
              <Ways actions={actions} />
            ) : (
              <Answer open={open} onApprove={onApprove} onDecline={onDecline} />
            )}
          </div>
        </div>
      </div>
    </div>
  )
}

// Heading is the ask's icon, title and detail.
function Heading({
  icon,
  title,
  detail,
}: {
  icon?: ReactNode
  title: string
  detail?: ReactNode
}) {
  return (
    <div className="flex min-w-0 gap-2.5 px-3 pt-3 pb-2">
      {icon ? (
        <span
          aria-hidden
          className="bg-foreground/6 text-foreground-alt grid size-8 shrink-0 place-items-center rounded-md [&>svg]:size-4"
        >
          {icon}
        </span>
      ) : null}
      <div className="min-w-0 flex-1">
        <p className="text-foreground m-0 text-sm font-medium">{title}</p>
        {detail ? (
          <p className="text-foreground-alt m-0 mt-0.5 text-xs">{detail}</p>
        ) : null}
      </div>
    </div>
  )
}

// Pending is an unanswered ask's progress: Sending while its answer goes,
// otherwise the countdown when it has a deadline.
function Pending({
  sending,
  deadline,
}: {
  sending: boolean
  deadline?: number
}) {
  if (sending) return <Shimmer active>Sending…</Shimmer>
  return deadline === undefined ? null : <Countdown deadline={deadline} />
}

// Strip is the band behind the card's top edge: an open ask's why, or what
// became of a lapsed ask. A lapse is news the reader did not ask for, so its
// strip is a status region and a screen reader says what became of the ask.
function Strip({
  lapsed,
  label,
  tone,
  text,
}: {
  lapsed: boolean
  label: string
  tone: string
  text: string
}) {
  return (
    <div
      role={lapsed ? 'status' : undefined}
      className={cn(
        'mx-4 -mb-2 rounded-t-md px-3 pt-1 pb-3 text-xs transition-colors duration-200',
        tone,
      )}
    >
      <p
        key={label}
        className="motion-safe:animate-in fade-in-0 m-0 flex min-w-0 items-baseline gap-1.5"
      >
        <span className="shrink-0 font-medium">{label}</span>
        <span aria-hidden className="opacity-50">
          ·
        </span>
        <span title={text} className="min-w-0 truncate opacity-90">
          {text}
        </span>
      </p>
    </div>
  )
}

// Ways are a lapsed ask's ways on, the first one primary.
function Ways({ actions }: { actions?: ApprovalAction[] }) {
  return actions?.map((a, i) => (
    <Press
      key={a.label}
      icon={a.icon}
      label={a.label}
      showLabel="always"
      primary={i === 0}
      onClick={a.onClick}
    />
  ))
}

// Answer is Decline and Approve, held while the ask is sending.
function Answer({
  open,
  onApprove,
  onDecline,
}: {
  open: boolean
  onApprove?: () => void
  onDecline?: () => void
}) {
  return (
    <>
      {onDecline ? (
        <Press
          label="Decline"
          showLabel="always"
          disabled={!open}
          onClick={onDecline}
        />
      ) : null}
      {onApprove ? (
        <Press
          icon={<LuCornerDownLeft aria-hidden className="size-3 opacity-60" />}
          label="Approve"
          showLabel="always"
          primary
          disabled={!open}
          aria-keyshortcuts="Enter"
          onClick={onApprove}
          className="flex-row-reverse"
        />
      ) : null}
    </>
  )
}

// Countdown is an open ask's time left, turning warm near the deadline and
// stopping at 0:00.
function Countdown({ deadline }: { deadline: number }) {
  // Tick each second and show whole seconds left, rounded up so 0:00 shows
  // only once the deadline has passed.
  const now = useClock(1000, true)
  const left = Math.max(0, deadline - now)
  const urgent = left <= URGENT_MS
  const secs = Math.ceil(left / 1000)
  return (
    <span className="inline-flex items-center gap-1.5">
      <LuClock aria-hidden className={cn('size-3', urgent && 'text-warning')} />
      <span>
        Expires in{' '}
        <span
          className={cn(
            'font-mono tabular-nums transition-colors duration-200',
            urgent ? 'text-warning' : 'text-foreground-alt',
          )}
        >
          {Math.floor(secs / 60)}:{String(secs % 60).padStart(2, '0')}
        </span>
      </span>
    </span>
  )
}

// Folded is an answered ask: one muted line with its mark, its sentence and
// any presses.
function Folded({
  approved,
  text,
  children,
}: {
  approved: boolean
  text: string
  children: ReactNode
}) {
  const Mark = approved ? LuCheck : LuX
  return (
    <div
      role="status"
      className="text-foreground-alt/72 motion-safe:animate-in fade-in-0 flex min-h-8 min-w-0 items-center gap-2 px-1 text-xs"
    >
      <span className="bg-foreground/10 text-foreground-alt motion-safe:animate-in zoom-in-95 grid size-4 shrink-0 place-items-center rounded-full">
        <Mark
          aria-label={approved ? 'Approved' : 'Declined'}
          className="size-2.5"
        />
      </span>
      <span title={text} className="min-w-0 flex-1 truncate">
        {text}
      </span>
      {children}
    </div>
  )
}
