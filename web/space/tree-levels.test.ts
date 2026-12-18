import { describe, expect, it } from 'vitest'

import { levelNodes } from './tree-levels.js'

const actions = { more: () => {}, retry: () => {} }

describe('levelNodes', () => {
  it('draws a reading level as placeholders sized to its expected items', () => {
    const rows = (expected?: number) =>
      levelNodes('t', new Map(), new Set(), actions, expected)
    expect(rows(2).map((n) => n.placeholder)).toEqual([0, 1])
    expect(rows().length).toBe(3)
    expect(rows(400).length).toBe(5)
    expect(rows(0).length).toBe(1)
    expect(rows(2).every((n) => n.muted && n.name === 'Loading')).toBe(true)
  })
})
