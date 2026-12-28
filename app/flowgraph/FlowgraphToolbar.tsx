import type { ReactNode } from 'react'
import { LuMaximize, LuMinus, LuNetwork, LuPlus } from 'react-icons/lu'

// FlowgraphToolbarProps configures FlowgraphToolbar.
export interface FlowgraphToolbarProps {
  scale: number
  // addNode is the press that opens the list of nodes to add.
  addNode: ReactNode
  onZoomIn: () => void
  onZoomOut: () => void
  onZoomReset: () => void
  onFit: () => void
  onTidy: () => void
}

// pressClass is a 28px icon press on the floating toolbar.
const pressClass =
  'focus-ring text-foreground-alt hover:bg-foreground/8 hover:text-foreground flex size-7 items-center justify-center rounded transition-colors [&_svg]:size-3.5'

/**
 * FlowgraphToolbar floats at the canvas's bottom left with the zoom
 * controls, Fit view, and Tidy layout, which returns moved nodes to the
 * automatic left-to-right layout.
 */
export function FlowgraphToolbar({
  scale,
  addNode,
  onZoomIn,
  onZoomOut,
  onZoomReset,
  onFit,
  onTidy,
}: FlowgraphToolbarProps) {
  return (
    <div
      role="toolbar"
      aria-label="Canvas"
      className="bg-background-panel border-foreground/10 shadow-menu absolute bottom-3 left-3 flex items-center gap-0.5 rounded-md border p-0.5"
      onPointerDown={(e) => e.stopPropagation()}
    >
      {addNode}
      <span aria-hidden className="bg-foreground/10 mx-0.5 h-4 w-px" />
      <button
        type="button"
        aria-label="Zoom out"
        title="Zoom out"
        className={pressClass}
        onClick={onZoomOut}
      >
        <LuMinus aria-hidden />
      </button>
      <button
        type="button"
        aria-label="Reset zoom to 100%"
        title="Reset zoom to 100%"
        onClick={onZoomReset}
        className="focus-ring text-foreground-alt hover:bg-foreground/8 hover:text-foreground h-7 w-12 rounded text-xs tabular-nums transition-colors"
      >
        {Math.round(scale * 100)}%
      </button>
      <button
        type="button"
        aria-label="Zoom in"
        title="Zoom in"
        className={pressClass}
        onClick={onZoomIn}
      >
        <LuPlus aria-hidden />
      </button>
      <span aria-hidden className="bg-foreground/10 mx-0.5 h-4 w-px" />
      <button
        type="button"
        aria-label="Fit view"
        title="Fit view (F)"
        className={pressClass}
        onClick={onFit}
      >
        <LuMaximize aria-hidden />
      </button>
      <button
        type="button"
        aria-label="Tidy layout"
        title="Tidy layout"
        className={pressClass}
        onClick={onTidy}
      >
        <LuNetwork aria-hidden />
      </button>
    </div>
  )
}
