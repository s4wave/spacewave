import {
  useContext,
  useEffect,
  useRef,
  useState,
  type ComponentType,
} from 'react'
import * as r3f from '3d-tiles-renderer/r3f'

// CanvasDOMOverlay renders its children in a DOM layer over the canvas. The
// package exports it but its type declarations omit it.
const { CanvasDOMOverlay } = r3f as unknown as {
  CanvasDOMOverlay: ComponentType<r3f.CanvasDOMOverlayProps>
}

// Attribution is one entry the tiles renderer collects from the visible
// tiles: the provider's logo as an image, or its sorted copyright line.
export interface Attribution {
  type: 'string' | 'html' | 'image'
  value: unknown
}

// GlobeAttributionOverlay shows the attributions of the enclosing
// TilesRenderer at the canvas's bottom right, where the Map Tiles policies
// place data attributions, and updates them as tiles come into view. It
// replaces the renderer's own overlay, whose fixed bottom left position and
// image rules would break the logo's clear space. It must be a child of
// TilesRenderer; onHeight is as for GlobeAttribution.
export function GlobeAttributionOverlay({
  onHeight,
}: {
  onHeight: (height: number) => void
}) {
  const tiles = useContext(r3f.TilesRendererContext)
  const [attributions, setAttributions] = useState<readonly Attribution[]>([])
  useEffect(() => {
    if (!tiles) return
    let queued = false
    const update = () => {
      if (queued) return
      queued = true
      queueMicrotask(() => {
        queued = false
        setAttributions(tiles.getAttributions() as Attribution[])
      })
    }
    tiles.addEventListener('tile-visibility-change', update)
    tiles.addEventListener('load-tileset', update)
    return () => {
      tiles.removeEventListener('tile-visibility-change', update)
      tiles.removeEventListener('load-tileset', update)
    }
  }, [tiles])
  return (
    <CanvasDOMOverlay className="absolute right-0 bottom-0">
      <GlobeAttribution attributions={attributions} onHeight={onHeight} />
    </CanvasDOMOverlay>
  )
}

// GlobeAttribution draws the globe provider's logo, labeled "Google Maps",
// over the copyright line of the tiles in view, and reports its height to
// onHeight, 0 once it is gone, so the viewer keeps its own controls above
// it. onHeight must be stable, such as a state setter. The logo is 18 px
// tall, within the policies' 16 to 19 dp, with their clear space: 10 px on
// the left, right and top, and 5 px below.
export function GlobeAttribution({
  attributions,
  onHeight,
}: {
  attributions: readonly Attribution[]
  onHeight: (height: number) => void
}) {
  const ref = useRef<HTMLDivElement>(null)
  useEffect(() => {
    const el = ref.current
    if (!el) return
    const observer = new ResizeObserver(() => onHeight(el.offsetHeight))
    observer.observe(el)
    return () => {
      observer.disconnect()
      onHeight(0)
    }
  }, [onHeight])
  return (
    <div ref={ref} className="flex flex-col items-end">
      {attributions.map((attribution) => {
        const value = String(attribution.value ?? '')
        const key = `${attribution.type}:${value}`
        if (attribution.type === 'image') {
          return (
            <img
              key={key}
              src={value}
              alt="Google Maps"
              className="mx-2.5 mt-2.5 mb-1.25 block h-4.5 w-auto"
            />
          )
        }
        if (attribution.type === 'string' && value) {
          return (
            <div
              key={key}
              className="micro-ten px-2.5 pb-1.25 text-right text-white/85 text-shadow-sm"
            >
              {value}
            </div>
          )
        }
        return null
      })}
    </div>
  )
}
