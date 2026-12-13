import { LuCircleAlert, LuInbox } from 'react-icons/lu'

import { cn } from '@s4wave/web/style/utils.js'
import { Button } from '@s4wave/web/ui/button.js'
import { FactList } from '@s4wave/web/ui/FactList.js'
import { factGrid } from '@s4wave/web/ui/fact-list-classes.js'

import type { ViewerStatusProps } from './viewer-status.js'

export type { ViewerStatusProps } from './viewer-status.js'

// padClass insets a row from the pane's edge as the bar is.
const padClass = 'viewer-inset-x'

// rowClass is one row of the viewer body: a fact row tall, padded as the bar.
const rowClass = cn(
  'min-h-viewer-fact-row flex items-center gap-2 text-xs',
  padClass,
)

// markClass is the column a row's icon sits in, the bar's icon column, so the
// row's text starts under the bar's title.
const markClass = 'flex shrink-0 [&_svg]:size-3.5'

const skeletonClass =
  'bg-foreground/10 h-2 rounded-xs motion-safe:animate-pulse'

// labelWidths and valueWidths vary the skeleton rows so they read as facts.
// A value bar is as long as a fact's value, a name or a short identifier,
// whatever the pane's width: a bar sized by the pane grows into a slab across
// a wide tab. max-w-full lets it give way in a narrow pane.
const labelWidths = ['w-12', 'w-16', 'w-20']
const valueWidths = ['w-40', 'w-64', 'w-52', 'w-72', 'w-56']

// rowFades dims each skeleton row after the first, so the block trails off
// instead of ending on a hard edge. Rows past the list keep the last step.
const rowFades = ['', 'opacity-80', 'opacity-60', 'opacity-45', 'opacity-30']

/**
 * ViewerStatus draws a viewer's waiting, failed or empty state in the viewer
 * pane, under the viewer's bar. It sizes by its containers, not the window:
 * rows keep the fact row's height and the pane's padding, and the skeleton
 * rows sit in a FactList, so their label column is the one the viewer's facts
 * take at the same width. Waiting draws skeleton rows under a line naming
 * what is read, or the line alone. The rows carry no dividers, as fact rows
 * carry none, and their bars keep a fact's length in a pane of any width. Failed is a notice row with Retry when a
 * read can run again. Empty is one muted row.
 */
export function ViewerStatus(props: ViewerStatusProps) {
  if (props.state === 'waiting' && props.rows === 0) {
    return (
      <p role="status" className={cn(rowClass, 'text-foreground-alt shrink-0')}>
        Loading {props.what}
      </p>
    )
  }

  if (props.state === 'waiting') {
    return (
      <div
        role="status"
        className="text-foreground-alt flex h-full min-h-0 w-full flex-col overflow-hidden"
      >
        <p className={rowClass}>Loading {props.what}</p>
        <div className={padClass}>
          <FactList>
            {Array.from({ length: props.rows ?? 5 }, (_, i) => (
              <div
                key={i}
                aria-hidden
                className={cn(
                  factGrid,
                  'min-h-viewer-fact-row items-center',
                  rowFades[Math.min(i, rowFades.length - 1)],
                )}
              >
                <span className="flex">
                  <span
                    className={cn(
                      skeletonClass,
                      labelWidths[i % labelWidths.length],
                    )}
                  />
                </span>
                <span className="flex min-w-0">
                  <span
                    className={cn(
                      skeletonClass,
                      'max-w-full',
                      valueWidths[i % valueWidths.length],
                    )}
                  />
                </span>
              </div>
            ))}
          </FactList>
        </div>
      </div>
    )
  }

  if (props.state === 'failed') {
    return (
      <div
        role="alert"
        className={cn(
          rowClass,
          'border-foreground/8 bg-destructive/6 text-foreground shrink-0 border-b py-1',
        )}
      >
        <span aria-hidden className={cn(markClass, 'text-destructive')}>
          <LuCircleAlert />
        </span>
        <span className="max-w-prose min-w-0 flex-1 leading-snug break-words">
          {props.message}
        </span>
        {props.retry ? (
          <Button
            variant="outline"
            size="xs"
            className="shrink-0"
            onClick={props.retry}
          >
            {props.retryLabel ?? 'Retry'}
          </Button>
        ) : null}
      </div>
    )
  }

  return (
    <p className={cn(rowClass, 'text-foreground-alt/70 shrink-0')}>
      <span aria-hidden className={markClass}>
        {props.icon ?? <LuInbox />}
      </span>
      <span className="max-w-prose min-w-0 flex-1 leading-snug">
        {props.message}
      </span>
    </p>
  )
}
