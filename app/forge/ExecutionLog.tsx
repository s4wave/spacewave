import { useEffect, useMemo, useRef, type ReactNode } from 'react'

import type { Execution } from '@go/github.com/s4wave/spacewave/forge/execution/execution.pb.js'
import { ViewerStatus } from '@s4wave/web/object/ViewerStatus.js'

// logLevelColor returns a text color class for a log level.
function logLevelColor(level: string): string {
  switch (level) {
    case 'error':
      return 'text-destructive'
    case 'warn':
      return 'text-warning'
    case 'debug':
      return 'text-foreground-alt/60'
    default:
      return 'text-foreground'
  }
}

// ExecutionLog is the execution's log as a stream filling the pane: it opens
// at its tail and follows new entries while the reader stays at the bottom.
// empty replaces the pane's empty status, for a log shown inside a list.
export function ExecutionLog({
  logEntries,
  empty,
}: {
  logEntries: Execution['logEntries']
  empty?: ReactNode
}) {
  const scrollRef = useRef<HTMLDivElement>(null)
  const followRef = useRef(true)
  const entries = logEntries ?? []

  // Key each entry by its time, level and text, counting repeats, since
  // entries carry no id and a log only grows.
  const keys = useMemo(() => {
    const seen = new Map<string, number>()
    return (logEntries ?? []).map((entry) => {
      const base = `${entry.timestamp?.getTime() ?? ''}:${entry.level ?? ''}:${entry.message ?? ''}`
      const n = seen.get(base) ?? 0
      seen.set(base, n + 1)
      return `${base}:${n}`
    })
  }, [logEntries])

  // Keep the tail in view as entries arrive, unless the reader scrolled up.
  useEffect(() => {
    const el = scrollRef.current
    if (el && followRef.current) el.scrollTop = el.scrollHeight
  }, [entries.length])

  // An execution with no output yet says so in the pane.
  if (entries.length === 0) {
    return empty ?? <ViewerStatus state="empty" message="No log output yet." />
  }

  // Follow the tail only while the reader is at the bottom.
  const onScroll = () => {
    const el = scrollRef.current
    if (!el) return
    followRef.current = el.scrollHeight - el.scrollTop - el.clientHeight < 8
  }

  return (
    <div
      ref={scrollRef}
      role="log"
      aria-label="Execution log"
      tabIndex={0}
      onScroll={onScroll}
      className="viewer-inset-x min-h-0 flex-1 overflow-y-auto py-2"
    >
      {entries.map((entry, index) => (
        <div
          key={keys[index]}
          className="flex gap-2 font-mono text-xs leading-relaxed"
        >
          {entry.level && (
            <span className={logLevelColor(entry.level)}>
              [{entry.level.toUpperCase()}]
            </span>
          )}
          <span className="text-foreground min-w-0 flex-1 break-all whitespace-pre-wrap">
            {entry.message}
          </span>
        </div>
      ))}
    </div>
  )
}
