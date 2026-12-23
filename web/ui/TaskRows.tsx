// Adapted from Beautiful UI's TaskRows
// (https://www.beautifului.dev/#task-rows).
// Copyright (c) 2026 Shane Levine. Licensed under the MIT License; the full
// license text is in ATTRIBUTION.md.
// SPDX-License-Identifier: MIT
import { useState, type ReactNode } from 'react'
import {
  LuCheck,
  LuChevronDown,
  LuMinus,
  LuPause,
  LuSquare,
  LuX,
} from 'react-icons/lu'

import { cn } from '@s4wave/web/style/utils.js'

/**
 * TaskStatus is where one task of a plan stands: waiting to start, running,
 * done, failed, blocked on an input, skipped as not needed, or stopped by the
 * person mid-run. Done, error, skipped and stopped are settled.
 */
export type TaskStatus =
  | 'pending'
  | 'running'
  | 'done'
  | 'error'
  | 'blocked'
  | 'skipped'
  | 'stopped'

/** TaskDetail is one line under an opened task: what it did and a measure. */
type TaskDetail = { label: string; meta?: string }

/**
 * TaskRow is one task of a plan. key is stable across updates; meta is the
 * short measure at the end of the line, such as "7 files". open shows the
 * details until the reader closes them, for details the reader needs, such
 * as why a task is blocked.
 */
export type TaskRow = {
  key: string
  label: string
  status: TaskStatus
  meta?: string
  details?: TaskDetail[]
  open?: boolean
}

// pills names each status that shows a pill and the pill's tone. A pending
// or running task shows its ring instead.
const pills: Partial<Record<TaskStatus, { label: string; tone: string }>> = {
  done: { label: 'Done', tone: 'bg-success/10 text-success' },
  error: { label: 'Failed', tone: 'bg-error-bg text-error' },
  blocked: { label: 'Blocked', tone: 'bg-warning/10 text-warning' },
  skipped: { label: 'Skipped', tone: 'bg-foreground/6 text-foreground-alt' },
  stopped: { label: 'Stopped', tone: 'bg-foreground/6 text-foreground-alt' },
}

/**
 * TaskRows is a plan's tasks in order, each with its number or outcome, its
 * label, a measure and a status pill. A task with details opens to them in
 * place; the reader's toggles last until the component unmounts.
 */
export function TaskRows({ rows }: { rows: TaskRow[] }) {
  // flipped holds the tasks the reader toggled away from their row's open,
  // so a task that becomes open in a later update opens unless the reader
  // already closed it.
  const [flipped, setFlipped] = useState<ReadonlySet<string>>(() => new Set())

  // toggle flips one task open or closed.
  const toggle = (key: string) =>
    setFlipped((prev) => {
      const next = new Set(prev)
      if (!next.delete(key)) next.add(key)
      return next
    })

  return (
    <ol className="border-foreground/10 m-0 flex w-full min-w-0 list-none flex-col overflow-hidden rounded-lg border p-0">
      {rows.map((row, i) => (
        <Task
          key={row.key}
          row={row}
          n={i + 1}
          open={!!row.open !== flipped.has(row.key)}
          onToggle={() => toggle(row.key)}
        />
      ))}
    </ol>
  )
}

// Task is one row: its line, a button when it has details, and the details
// while open.
function Task({
  row,
  n,
  open,
  onToggle,
}: {
  row: TaskRow
  n: number
  open: boolean
  onToggle: () => void
}) {
  // A row opens only when it has details; the details mount only while open.
  const opens = (row.details?.length ?? 0) > 0
  const shown = opens && open
  const pill = pills[row.status]
  const line = (
    <>
      <span className="grid size-6 shrink-0 place-items-center">
        <TaskMark status={row.status} n={n} />
      </span>
      <span
        className={cn(
          'min-w-0 flex-1 truncate font-medium',
          row.status === 'skipped'
            ? 'text-foreground-alt line-through'
            : 'text-foreground',
        )}
      >
        {row.label}
      </span>
      {row.meta ? (
        <span className="text-foreground-alt shrink-0 text-xs tabular-nums">
          {row.meta}
        </span>
      ) : null}
      {pill ? (
        <span
          className={cn(
            'motion-safe:animate-in fade-in-0 inline-flex h-5 shrink-0 items-center rounded-full px-2 text-xs font-medium',
            pill.tone,
          )}
        >
          {pill.label}
        </span>
      ) : null}
      {opens ? (
        <LuChevronDown
          aria-hidden
          className={cn(
            'text-foreground-alt/62 size-3.5 shrink-0 transition-transform duration-300 motion-reduce:transition-none',
            shown && 'rotate-180',
          )}
        />
      ) : null}
    </>
  )

  return (
    <li className="border-foreground/10 min-w-0 border-b last:border-0">
      {opens ? (
        <button
          type="button"
          aria-expanded={shown}
          aria-current={row.status === 'running' ? 'step' : undefined}
          onClick={onToggle}
          className="hover:bg-foreground/6 focus-visible:outline-brand flex h-10 w-full min-w-0 cursor-pointer items-center gap-2.5 px-2.5 text-left transition-colors focus-visible:outline-2 focus-visible:-outline-offset-2"
        >
          {line}
        </button>
      ) : (
        <div
          aria-current={row.status === 'running' ? 'step' : undefined}
          className="flex h-10 min-w-0 items-center gap-2.5 px-2.5"
        >
          {line}
        </div>
      )}

      {shown ? (
        <div className="motion-safe:animate-in fade-in-0 slide-in-from-top-2 mb-2.5 grid grid-cols-[1.5rem_1fr] gap-2.5 px-2.5">
          <span aria-hidden className="bg-foreground/10 mx-auto h-full w-px" />
          <ul className="m-0 flex min-w-0 list-none flex-col gap-1.5 p-0">
            {row.details?.map((d) => (
              <li
                key={d.label}
                className="flex min-w-0 items-center justify-between gap-3 text-xs"
              >
                <span className="text-foreground-alt min-w-0 truncate">
                  {d.label}
                </span>
                {d.meta ? (
                  <span className="text-foreground-alt/62 shrink-0 font-mono tabular-nums">
                    {d.meta}
                  </span>
                ) : null}
              </li>
            ))}
          </ul>
        </div>
      ) : null}
    </li>
  )
}

/**
 * TaskMark is a task's leading mark: its number in a ring while it waits or
 * runs, the ring turning while it runs, and a badge once it has an outcome.
 */
export function TaskMark({ status, n }: { status: TaskStatus; n: number }) {
  switch (status) {
    case 'pending':
    case 'running':
      return <Ring n={n} active={status === 'running'} />
    case 'done':
      return (
        <Badge label="Done" tone="bg-success text-background-deep">
          <LuCheck className="size-3" strokeWidth={3.5} />
        </Badge>
      )
    case 'error':
      return (
        <Badge label="Failed" tone="bg-error text-background-deep">
          <LuX className="size-3" strokeWidth={3.5} />
        </Badge>
      )
    case 'blocked':
      return (
        <Badge label="Blocked" tone="bg-warning text-background-deep">
          <LuPause className="size-3" strokeWidth={3} />
        </Badge>
      )
    case 'skipped':
      return (
        <Badge label="Skipped" tone="bg-foreground/10 text-foreground-alt">
          <LuMinus className="size-3" strokeWidth={3} />
        </Badge>
      )
    case 'stopped':
      return (
        <Badge label="Stopped" tone="bg-foreground/45 text-background-deep">
          <LuSquare className="size-2" fill="currentColor" strokeWidth={0} />
        </Badge>
      )
  }
}

// RING_SIZE, RING_STROKE and RING_CIRC size the step ring: a 24px circle
// whose running arc covers 28% of its circumference.
const RING_SIZE = 24
const RING_STROKE = 2
const RING_CIRC = Math.PI * (RING_SIZE - RING_STROKE)

// Ring is a waiting or running task's number in a ring; the ring's arc
// turns while the task runs.
function Ring({ n, active }: { n: number; active: boolean }) {
  const r = (RING_SIZE - RING_STROKE) / 2
  return (
    <span
      role="img"
      aria-label={active ? `Step ${n}, running` : `Step ${n}, waiting`}
      className="relative grid size-6 shrink-0 place-items-center"
    >
      <svg
        aria-hidden
        viewBox={`0 0 ${RING_SIZE} ${RING_SIZE}`}
        className={cn(
          'absolute inset-0 size-6',
          active && 'motion-safe:animate-spin',
        )}
      >
        <circle
          cx={RING_SIZE / 2}
          cy={RING_SIZE / 2}
          r={r}
          fill="none"
          strokeWidth={RING_STROKE}
          className="stroke-foreground/10"
        />
        {active ? (
          <circle
            cx={RING_SIZE / 2}
            cy={RING_SIZE / 2}
            r={r}
            fill="none"
            strokeWidth={RING_STROKE}
            strokeLinecap="round"
            strokeDasharray={`${RING_CIRC * 0.28} ${RING_CIRC * 0.72}`}
            className="stroke-brand"
          />
        ) : null}
      </svg>
      <span
        aria-hidden
        className="text-foreground relative text-xs font-semibold tabular-nums"
      >
        {n}
      </span>
    </span>
  )
}

// Badge is a settled task's round outcome mark.
function Badge({
  label,
  tone,
  children,
}: {
  label: string
  tone: string
  children: ReactNode
}) {
  return (
    <span
      role="img"
      aria-label={label}
      className={cn(
        'motion-safe:animate-in zoom-in-95 grid size-5.5 shrink-0 place-items-center rounded-full',
        tone,
      )}
    >
      {children}
    </span>
  )
}
