import { resourceContent } from '@aptre/bldr-sdk/hooks/index.js'
import type { Resource } from '@aptre/bldr-sdk/hooks/useResource.js'
import type { ViewerStatusProps } from '@s4wave/web/object/ViewerStatus.js'
import { resourceStatus } from '@s4wave/web/object/viewer-status.js'

// sendFailedMessage is the notice for an edit the canvas did not accept.
export const sendFailedMessage =
  'Could not save the last change to this canvas, so it was undone.'

// CanvasViewState is what the Canvas viewer draws, derived from its canvas
// watch as CanvasViewer.tla models it: the watch's status in place of the
// stage until a canvas arrives, then the stage with at most one line over it
// while the watch reads again or has failed, and a notice for a failed edit.
// readOnly is set while the canvas handle is not live: the stage offers no
// edit and a line says why.
export type CanvasViewState =
  | { body: 'status'; status: ViewerStatusProps }
  | {
      body: 'stage'
      notice?: ViewerStatusProps
      action?: string
      empty: boolean
      readOnly: boolean
    }

// readOnlyMessage says why a kept canvas offers no edit.
export const readOnlyMessage = 'Editing returns once the canvas is read again.'

/**
 * canvasViewState derives the drawn state from the canvas watch, whether the
 * canvas handle is live to send edits on, the failed edit's message, and
 * whether the canvas the person sees holds no node. Until
 * a canvas arrives the watch's wait or failure takes the body. Once one
 * arrived the stage keeps it: a watch reading again draws a waiting line over
 * it, and a failed watch, such as one past its reconnect backoff, draws its
 * failure with Retry over the last canvas. A failed canvas never claims to be
 * empty.
 */
export function canvasViewState(
  watch: Resource<unknown>,
  live: boolean,
  actionError: string | null,
  empty: boolean,
): CanvasViewState {
  const status = resourceStatus('the canvas', watch)
  if (resourceContent(watch) == null) {
    return {
      body: 'status',
      status:
        status?.state === 'failed'
          ? status
          : { state: 'waiting', what: 'the canvas', rows: 0 },
    }
  }
  const notice: ViewerStatusProps | undefined =
    status?.state === 'failed'
      ? status
      : watch.loading
        ? { state: 'waiting', what: 'the canvas again', rows: 0 }
        : undefined
  return {
    body: 'stage',
    notice,
    action: actionError ?? undefined,
    empty: empty && !watch.error && live,
    readOnly: !live,
  }
}
