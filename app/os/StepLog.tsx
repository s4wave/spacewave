import { useLayoutEffect, useRef } from 'react'
import { LuCircleAlert, LuLoaderCircle, LuRefreshCw } from 'react-icons/lu'

import { pressClass } from './setup-styles.js'
import {
  useStepLog,
  type StepLogRef,
  type StepLogState,
  type TaskLogSource,
} from './step-log.js'

/**
 * StepLog shows one step's live log, pinned to the newest line until the
 * person scrolls up to read, and says when the stream opens, ends or fails.
 */
export function StepLog(props: { source: TaskLogSource; step: StepLogRef }) {
  const { state, retry } = useStepLog(props.source, props.step)
  const pre = useRef<HTMLPreElement>(null)
  const pinned = useRef(true)
  useLayoutEffect(() => {
    const el = pre.current
    if (el && pinned.current) el.scrollTop = el.scrollHeight
  }, [state.lines])
  const empty = state.lines.length === 0
  return (
    <div className="flex flex-col gap-1">
      <StepLogStatus state={state} retry={retry} />
      {!empty && (
        <pre
          ref={pre}
          aria-label={`Log of ${props.step.taskName}`}
          tabIndex={0}
          onScroll={(e) => {
            const el = e.currentTarget
            pinned.current =
              el.scrollHeight - el.scrollTop - el.clientHeight < 8
          }}
          className="bg-background-dark/40 focus-ring text-metadata max-h-72 overflow-auto rounded p-2 font-mono font-normal whitespace-pre-wrap"
        >
          {state.dropped > 0 && `(${state.dropped} earlier lines not shown)\n`}
          {state.lines.map((l) => l.text).join('\n')}
        </pre>
      )}
    </div>
  )
}

// StepLogStatus states the follow's phase in one line.
function StepLogStatus(props: { state: StepLogState; retry: () => void }) {
  const s = props.state
  const cap = s.truncated
    ? ' The step wrote more than the live stream keeps; the full log arrives when it ends.'
    : ''
  switch (s.phase) {
    case 'opening':
      return (
        <p
          role="status"
          className="text-foreground-alt flex items-center gap-2"
        >
          <LuLoaderCircle
            aria-hidden
            className="size-3.5 motion-safe:animate-spin"
          />
          Opening the log.
        </p>
      )
    case 'live':
      return (
        <p role="status" className="text-foreground-alt">
          {s.lines.length === 0
            ? 'No output yet. New lines show as the step writes them.'
            : 'Following the live log.'}
          {cap}
        </p>
      )
    case 'ended':
      return (
        <p role="status" className="text-foreground-alt">
          {s.lines.length === 0
            ? 'The step ended without output.'
            : 'The step ended.'}
        </p>
      )
    case 'failed':
      return (
        <div className="flex flex-wrap items-center gap-2">
          <p role="alert" className="text-destructive flex items-center gap-2">
            <LuCircleAlert aria-hidden className="size-3.5" />
            The log stopped: {s.error}
          </p>
          <button type="button" onClick={props.retry} className={pressClass}>
            <LuRefreshCw aria-hidden />
            Resume log
          </button>
        </div>
      )
  }
}
