import { afterEach, describe, expect, it, vi } from 'vitest'
import type { CursorImage } from '../../media/frametrack/frametrack.pb.js'
import { clearCursorCssCache, cursorImageToCss } from './cursor-plane.js'

describe('cursor-plane LRU cache', () => {
  afterEach(() => {
    clearCursorCssCache()
    vi.unstubAllGlobals()
  })

  it('reuses cached CSS data URLs for repeated identical RGBA cursors', () => {
    let encodeCount = 0
    vi.stubGlobal(
      'ImageData',
      class {
        data: Uint8ClampedArray
        width: number
        height: number
        constructor(data: Uint8ClampedArray, width: number, height: number) {
          this.data = data
          this.width = width
          this.height = height
        }
      },
    )
    vi.stubGlobal('document', {
      createElement: () => ({
        width: 0,
        height: 0,
        getContext: () => ({
          putImageData: () => {},
        }),
        toDataURL: () => `data:image/png;base64,FAKE_${++encodeCount}`,
      }),
    })

    const rgba = new Uint8Array([
      255, 0, 0, 255, 0, 255, 0, 255, 0, 0, 255, 255, 255, 255, 255, 255,
    ])
    const cur: CursorImage = {
      width: 2,
      height: 2,
      hotspotX: 1,
      hotspotY: 0,
      rgba,
      hidden: false,
      systemDefault: false,
    }

    const first = cursorImageToCss(cur)
    const second = cursorImageToCss(cur)
    expect(first).toBe(second)
    expect(encodeCount).toBe(1)
    expect(first).toBe('url("data:image/png;base64,FAKE_1") 1 0, auto')
  })

  it('bounds cache growth across >16 distinct cursor shapes', () => {
    let encodeCount = 0
    vi.stubGlobal(
      'ImageData',
      class {
        constructor(
          public data: Uint8ClampedArray,
          public width: number,
          public height: number,
        ) {}
      },
    )
    vi.stubGlobal('document', {
      createElement: () => ({
        width: 0,
        height: 0,
        getContext: () => ({
          putImageData: () => {},
        }),
        toDataURL: () => `data:image/png;base64,SHAPE_${++encodeCount}`,
      }),
    })

    const shapes: CursorImage[] = Array.from({ length: 20 }, (_, i) => ({
      width: 1,
      height: 1,
      hotspotX: 0,
      hotspotY: 0,
      rgba: new Uint8Array([i, 10, 20, 255]),
      hidden: false,
      systemDefault: false,
    }))
    for (const s of shapes) {
      cursorImageToCss(s)
    }
    expect(encodeCount).toBe(20)
    // Shape 19 (most recent) must hit the cache.
    cursorImageToCss(shapes[19])
    expect(encodeCount).toBe(20)
    // Shape 0 (oldest, evicted past 16 entries) must re-encode.
    cursorImageToCss(shapes[0])
    expect(encodeCount).toBe(21)
  })
})
