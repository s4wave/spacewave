import type { ReactNode } from 'react'

import { ViewerStage } from '@s4wave/web/object/ViewerFloat.js'
import { ViewerStatus } from '@s4wave/web/object/ViewerStatus.js'

import { readOnlyMessage, type CanvasViewState } from './canvas-view-state.js'

export interface CanvasViewProps {
  // view is the derived state to draw.
  view: CanvasViewState
  // onDismiss clears the failed edit's notice.
  onDismiss: () => void
  // children is the canvas, drawn on the stage.
  children: ReactNode
}

// noticesClass floats the notices over the stage's top edge, clear of the
// canvas's tool palette on the left and its minimap at the bottom right, on a
// card that keeps them readable over any node. Drawn over the stage, a notice
// never changes the stage's box, so nodes stay put while one comes and goes.
const noticesClass =
  'border-foreground/10 bg-background/94 absolute top-2 right-2 left-14 z-20 flex flex-col overflow-hidden rounded-md border shadow-md [&>*:last-child]:border-b-0'

// CanvasView draws the canvas viewer's state: the status in place of the
// stage, or the stage with its notices floating over it and a hint over an
// empty canvas. The hint hides while the first text is being typed.
export function CanvasView({ view, onDismiss, children }: CanvasViewProps) {
  if (view.body === 'status') return <ViewerStatus {...view.status} />
  const notices = view.notice || view.action || view.readOnly
  return (
    <ViewerStage media="still" className="group/canvas-stage">
      {view.empty && (
        <p className="text-foreground-alt pointer-events-none absolute inset-0 z-10 flex items-center justify-center px-4 text-center text-xs group-has-[[data-canvas-pending-text]]/canvas-stage:hidden">
          Empty canvas. Pick a tool on the left to add an object.
        </p>
      )}
      {children}
      {notices ? (
        <div data-testid="canvas-notices" className={noticesClass}>
          {view.notice ? <ViewerStatus {...view.notice} /> : null}
          {view.readOnly ? (
            <p className="text-foreground-alt viewer-inset-x min-h-viewer-fact-row flex items-center text-xs">
              {readOnlyMessage}
            </p>
          ) : null}
          {view.action ? (
            <ViewerStatus
              state="failed"
              message={view.action}
              retry={onDismiss}
              retryLabel="Dismiss"
            />
          ) : null}
        </div>
      ) : null}
    </ViewerStage>
  )
}
