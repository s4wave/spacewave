import type {
  CursorImage,
  DisplayResize,
} from '@s4wave/core/frametrack/frametrack.pb.js'

const maxCursorDimension = 256

/**
 * cursorImageToCss converts a frametrack CursorImage into a CSS cursor value
 * rendered locally by the OS/browser at 0 ms lag with exact hotspot alignment.
 */
export function cursorImageToCss(cursor: CursorImage | undefined): string {
  if (!cursor || cursor.systemDefault) {
    return 'auto'
  }
  if (cursor.hidden) {
    return 'none'
  }
  const width = cursor.width ?? 0
  const height = cursor.height ?? 0
  const rgba = cursor.rgba
  if (
    width <= 0 ||
    height <= 0 ||
    width > maxCursorDimension ||
    height > maxCursorDimension ||
    !rgba ||
    rgba.byteLength !== width * height * 4
  ) {
    return 'auto'
  }
  if (typeof document === 'undefined') {
    return 'auto'
  }

  const canvas = document.createElement('canvas')
  canvas.width = width
  canvas.height = height
  const ctx = canvas.getContext('2d')
  if (!ctx) {
    return 'auto'
  }
  const copy = new Uint8ClampedArray(rgba.byteLength)
  copy.set(rgba)
  ctx.putImageData(new ImageData(copy, width, height), 0, 0)
  const dataUrl = canvas.toDataURL('image/png')
  const hx = Math.min(width - 1, Math.max(0, cursor.hotspotX ?? 0))
  const hy = Math.min(height - 1, Math.max(0, cursor.hotspotY ?? 0))
  return `url("${dataUrl}") ${hx} ${hy}, auto`
}

/**
 * observeDisplayResize watches a viewer pane and emits debounced HiDPI
 * DisplayResize updates rounded to even H.264 pixel dimensions.
 */
export function observeDisplayResize(
  pane: HTMLElement,
  onResize: (resize: DisplayResize) => void,
): () => void {
  let timer = 0
  let lastKey = ''
  const emit = () => {
    const dpr = Math.min(4, Math.max(1, window.devicePixelRatio || 1))
    const width = Math.max(
      320,
      Math.min(3840, Math.round(pane.clientWidth * dpr) & ~1),
    )
    const height = Math.max(
      240,
      Math.min(2400, Math.round(pane.clientHeight * dpr) & ~1),
    )
    const scaleMilli = Math.round(dpr * 1000)
    const key = `${width}x${height}@${scaleMilli}`
    if (key === lastKey) return
    lastKey = key
    onResize({ width, height, scaleMilli })
  }
  const schedule = () => {
    clearTimeout(timer)
    timer = window.setTimeout(emit, 120)
  }
  const observer = new ResizeObserver(schedule)
  observer.observe(pane)
  schedule()
  return () => {
    clearTimeout(timer)
    observer.disconnect()
  }
}
