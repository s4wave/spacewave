import { FrameObjectBody } from '../frame/FrameObjectBody.js'
import type { FrameObjectState } from '../frame/frame-object-state.js'
import type { FrameSource } from '../frame/play-frames.js'

/** CameraViewProps declares the Camera's watched state and view-only source. */
export interface CameraViewProps {
  view: FrameObjectState
  source?: FrameSource
  // onOpenFlowgraph opens the Flowgraph node producing or bound to this Camera.
  onOpenFlowgraph?: () => void
}

/**
 * CameraView gives the whole pane to the Camera's picture or its current
 * wait. The tab names the Camera, and the picture floats its Device,
 * Flowgraph link (when present), and Fullscreen.
 */
export function CameraView({ view, source, onOpenFlowgraph }: CameraViewProps) {
  return (
    <div className="bg-background-primary flex h-full w-full flex-col">
      <FrameObjectBody
        view={view}
        source={source}
        label="Camera"
        onOpenFlowgraph={onOpenFlowgraph}
      />
    </div>
  )
}
