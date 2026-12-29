import { type RefObject, useCallback, useSyncExternalStore } from 'react'
import { LuGitBranch, LuMaximize, LuMinimize, LuServer } from 'react-icons/lu'

import {
  ViewerFloat,
  ViewerFloatPress,
} from '@s4wave/web/object/ViewerFloat.js'
import { viewerFloatCardClass } from '@s4wave/web/object/viewer-float.js'
import { cn } from '@s4wave/web/style/utils.js'

// subscribeFullscreen calls change whenever an element enters or leaves
// fullscreen.
function subscribeFullscreen(change: () => void): () => void {
  document.addEventListener('fullscreenchange', change)
  return () => document.removeEventListener('fullscreenchange', change)
}

// useFullscreen follows whether el is the document's fullscreen element, and
// toggles it. toggle is undefined where the browser refuses fullscreen.
function useFullscreen(el: RefObject<HTMLElement | null>) {
  const full = useSyncExternalStore(
    subscribeFullscreen,
    () => !!el.current && document.fullscreenElement === el.current,
    () => false,
  )
  const toggle = useCallback(() => {
    // A refused request leaves fullscreenchange unfired, so nothing changes.
    if (document.fullscreenElement === el.current) {
      void document.exitFullscreen().catch(() => {})
    } else {
      void el.current?.requestFullscreen().catch(() => {})
    }
  }, [el])
  const enabled = typeof document !== 'undefined' && document.fullscreenEnabled
  return { full, toggle: enabled ? toggle : undefined }
}

/** FramePictureFloat floats a view-only picture's Device and Fullscreen. */
export function FramePictureFloat({
  pane,
  device,
  onOpenFlowgraph,
}: {
  // pane is the element Fullscreen fills: the picture and its floats.
  pane: RefObject<HTMLElement | null>
  // device names the Device the picture comes from.
  device?: string
  // onOpenFlowgraph opens the producing Flowgraph node without starting work.
  onOpenFlowgraph?: () => void
}) {
  const fullscreen = useFullscreen(pane)
  if (!device && !fullscreen.toggle && !onOpenFlowgraph) return null
  return (
    <ViewerFloat at="tl" label="Picture">
      {device ? (
        <span className="text-foreground-alt @pane-cramped:hidden flex min-w-0 items-center gap-1 px-2 text-xs [&_svg]:size-3.5 [&_svg]:shrink-0">
          <LuServer aria-hidden />
          <span className="truncate" title={device}>
            {device}
          </span>
        </span>
      ) : null}
      {onOpenFlowgraph ? (
        <ViewerFloatPress
          label="Open in Flowgraph"
          icon={<LuGitBranch aria-hidden />}
          essential
          onClick={onOpenFlowgraph}
        />
      ) : null}
      {fullscreen.toggle ? (
        <ViewerFloatPress
          label={fullscreen.full ? 'Exit fullscreen' : 'Fullscreen'}
          icon={
            fullscreen.full ? (
              <LuMinimize aria-hidden />
            ) : (
              <LuMaximize aria-hidden />
            )
          }
          essential
          onClick={fullscreen.toggle}
        />
      ) : null}
    </ViewerFloat>
  )
}

/** FrameStalledNote says a held picture waits for frames to resume. */
export function FrameStalledNote() {
  return (
    <p
      role="status"
      className={cn(
        viewerFloatCardClass,
        'text-foreground-alt inset-x-2 bottom-2 mx-auto w-fit truncate px-2 py-1 text-xs',
      )}
    >
      Showing the last picture until frames resume
    </p>
  )
}
