import { afterEach, beforeEach, describe, expect, it, vi } from 'vitest'

import { formatRelativeTime } from './util.js'

const now = Date.UTC(2026, 11, 24, 12)

describe('formatRelativeTime', () => {
  beforeEach(() => {
    vi.useFakeTimers({ now })
  })
  afterEach(() => {
    vi.useRealTimers()
  })

  it('counts the days of a week and then gives the date', () => {
    const daysAgo = (days: number) => BigInt(now / 1000 - days * 86400)
    expect(formatRelativeTime(daysAgo(6))).toBe('6d ago')
    expect(formatRelativeTime(daysAgo(8))).toBe(
      new Date(now - 8 * 86400_000).toLocaleDateString(),
    )
  })
})
