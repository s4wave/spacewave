import { describe, expect, it } from 'vitest'

import { cursorImageToCss } from './cursor-plane.js'

describe('cursorImageToCss', () => {
  it('returns auto for undefined or systemDefault cursor', () => {
    expect(cursorImageToCss(undefined)).toBe('auto')
    expect(cursorImageToCss({ systemDefault: true })).toBe('auto')
  })

  it('returns none when cursor is hidden', () => {
    expect(cursorImageToCss({ hidden: true })).toBe('none')
  })

  it('returns auto for invalid dimensions or mismatched RGBA byte length', () => {
    expect(
      cursorImageToCss({
        width: 16,
        height: 16,
        rgba: new Uint8Array(10),
      }),
    ).toBe('auto')
    expect(
      cursorImageToCss({
        width: 300,
        height: 16,
        rgba: new Uint8Array(300 * 16 * 4),
      }),
    ).toBe('auto')
  })
})
