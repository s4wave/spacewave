import { useCallback, useEffect, useRef, type RefObject } from 'react'

import { MIN_SCALE, type Viewport } from '@s4wave/app/canvas/types.js'

import type { FlowgraphGraph } from './flowgraphGraph.js'
import { graphBounds, type Point } from './flowgraphLayout.js'

// FIT_PADDING is the screen margin Fit view leaves around the graph.
const FIT_PADDING = 64

// FIT_MAX_SCALE keeps Fit view from blowing a small graph up past life size.
const FIT_MAX_SCALE = 1.25

// AUTO_FIT_MIN_SCALE keeps the automatic fit readable on a narrow pane: a
// graph that would need less shows its start at this scale and pans for the
// rest. The Fit press still shows the whole graph.
const AUTO_FIT_MIN_SCALE = 0.4

// sameViewport reports whether two viewports frame the same view.
function sameViewport(a: Viewport, b: Viewport): boolean {
  return a.x === b.x && a.y === b.y && a.scale === b.scale
}

/**
 * useFitView frames the graph in the canvas. It fits when the canvas first
 * reports a size, and again on each resize until the person pans or zooms: the side column and pane settle their widths
 * after the first layout, so a single early fit would leave the graph
 * clipped. A moved node does not refit, since its place is the person's
 * layout. The returned fitTo serves the Fit and Tidy presses; only the
 * automatic fit keeps the AUTO_FIT_MIN_SCALE floor.
 */
export function useFitView({
  containerRef,
  graph,
  positions,
  viewport,
  setViewport,
}: {
  containerRef: RefObject<HTMLDivElement | null>
  graph: FlowgraphGraph
  positions: Map<string, Point>
  viewport: Viewport
  setViewport: (v: Viewport) => void
}): (at: Map<string, Point>, auto?: boolean) => void {
  // fitted is the viewport the last fit set. While the viewport still equals
  // it, nobody has panned or zoomed since.
  const fitted = useRef<Viewport | null>(null)

  const fitTo = useCallback(
    (at: Map<string, Point>, auto = false) => {
      const el = containerRef.current
      const bounds = graphBounds(graph, at)
      if (!el || !bounds) return
      const { width, height } = el.getBoundingClientRect()
      if (width <= 0 || height <= 0) return
      const scale = Math.max(
        MIN_SCALE,
        Math.min(
          FIT_MAX_SCALE,
          (width - 2 * FIT_PADDING) / bounds.width,
          (height - 2 * FIT_PADDING) / bounds.height,
        ),
      )
      const floored = auto && scale < AUTO_FIT_MIN_SCALE
      const s = floored ? AUTO_FIT_MIN_SCALE : scale
      const next = {
        x: floored
          ? FIT_PADDING - bounds.x * s
          : width / 2 - (bounds.x + bounds.width / 2) * s,
        y: height / 2 - (bounds.y + bounds.height / 2) * s,
        scale: s,
      }
      fitted.current = next
      setViewport(next)
    },
    [containerRef, graph, setViewport],
  )

  // latest holds the values a resize reads without re-subscribing.
  const latest = useRef({ viewport, positions, fitTo, nodeCount: 0 })
  useEffect(() => {
    latest.current = {
      viewport,
      positions,
      fitTo,
      nodeCount: graph.nodes.length,
    }
  }, [viewport, positions, fitTo, graph.nodes.length])

  // The observer fires once on observe and again on each resize.
  useEffect(() => {
    const el = containerRef.current
    if (!el || typeof ResizeObserver === 'undefined') return
    const observer = new ResizeObserver(([entry]) => {
      const r = entry?.contentRect
      const {
        viewport: v,
        positions: at,
        fitTo: fit,
        nodeCount,
      } = latest.current
      if (!r || r.width <= 0 || r.height <= 0 || nodeCount === 0) return
      const last = fitted.current
      if (!last || sameViewport(last, v)) fit(at, true)
    })
    observer.observe(el)
    return () => observer.disconnect()
  }, [containerRef])

  return fitTo
}
