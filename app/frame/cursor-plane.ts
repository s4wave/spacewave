import type {
  CursorImage,
  DisplayResize,
} from '@s4wave/media/frametrack/frametrack.pb.js'

const maxCursorDimension = 256
const maxCursorCacheEntries = 16

const cursorCssCache = new Map<string, string>()

/** clearCursorCssCache clears the bounded cursor CSS LRU cache (used in tests). */
export function clearCursorCssCache(): void {
  cursorCssCache.clear()
}

/** hashCursor builds a fast FNV-1a cache key over cursor geometry and RGBA bytes. */
function hashCursor(
  width: number,
  height: number,
  hx: number,
  hy: number,
  rgba: Uint8Array,
): string {
  let h1 = 0x811c9dc5
  let h2 = 0x01000193
  for (let i = 0; i < rgba.byteLength; i++) {
    const b = rgba[i]!
    h1 = Math.imul(h1 ^ b, 0x01000193) >>> 0
    h2 = Math.imul(h2 ^ (b + (i & 0xff)), 0x85ebca6b) >>> 0
  }
  return `${width}x${height}:${hx},${hy}:${rgba.byteLength}:${h1.toString(16)}:${h2.toString(16)}`
}

/**
 * cursorImageToCss converts a frametrack CursorImage into a CSS cursor value
 * rendered locally by the OS/browser at 0 ms lag with exact hotspot alignment,
 * caching recent cursor bitmaps in a bounded 16-entry LRU so repeated hover
 * transitions skip canvas allocation and PNG encoding.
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

  const hx = Math.min(width - 1, Math.max(0, cursor.hotspotX ?? 0))
  const hy = Math.min(height - 1, Math.max(0, cursor.hotspotY ?? 0))
  const key = hashCursor(width, height, hx, hy, rgba)
  const cached = cursorCssCache.get(key)
  if (cached !== undefined) {
    // Refresh LRU recency.
    cursorCssCache.delete(key)
    cursorCssCache.set(key, cached)
    return cached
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
  const css = `url("${dataUrl}") ${hx} ${hy}, auto`
  if (cursorCssCache.size >= maxCursorCacheEntries) {
    const oldest = cursorCssCache.keys().next().value
    if (oldest !== undefined) cursorCssCache.delete(oldest)
  }
  cursorCssCache.set(key, css)
  return css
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
