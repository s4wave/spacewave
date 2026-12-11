import { describe, expect, it } from 'vitest'

import {
  formatTimebase,
  formatTimecode,
  nominalFps,
  rulerTicks,
} from './smpte.js'

const ntscDrop = { fpsNum: 30000, fpsDen: 1001, dropFrame: true }

describe('formatTimecode', () => {
  it('matches the Go SmpteTimebase.FormatTimecode vectors', () => {
    expect(formatTimecode({ fpsNum: 30, fpsDen: 1 }, 0)).toBe('00:00:00:00')
    expect(formatTimecode({ fpsNum: 30, fpsDen: 1 }, 61_500_000_000n)).toBe(
      '00:01:01:15',
    )
    expect(formatTimecode(ntscDrop, 0)).toBe('00:00:00;00')
    expect(formatTimecode(ntscDrop, 60_000_000_000)).toBe('00:01:00;02')
  })

  it('counts whole frames and hours', () => {
    const tb = { fpsNum: 25, fpsDen: 1 }
    expect(formatTimecode(tb, 39_999_999)).toBe('00:00:00:00')
    expect(formatTimecode(tb, 40_000_000)).toBe('00:00:00:01')
    expect(formatTimecode(tb, 3_723_000_000_000)).toBe('01:02:03:00')
  })

  it('adds the timebase epoch', () => {
    const tb = { fpsNum: 24, fpsDen: 1, epochNs: 3_600_000_000_000n }
    expect(formatTimecode(tb, 1_500_000_000)).toBe('01:00:01:12')
  })

  it('takes a fractional playhead time', () => {
    expect(formatTimecode({ fpsNum: 30, fpsDen: 1 }, 1_000_000_000.7)).toBe(
      '00:00:01:00',
    )
  })

  it('shows zero without a timebase', () => {
    expect(formatTimecode(undefined, 5e9)).toBe('00:00:00:00')
    expect(formatTimecode({ fpsNum: 0, fpsDen: 1 }, 5e9)).toBe('00:00:00:00')
  })
})

describe('nominalFps', () => {
  it('rounds a rational rate to its frame count', () => {
    expect(nominalFps(ntscDrop)).toBe(30)
    expect(nominalFps({ fpsNum: 60000, fpsDen: 1001 })).toBe(60)
    expect(nominalFps({ fpsNum: 24, fpsDen: 1 })).toBe(24)
  })
})

describe('rulerTicks', () => {
  it('picks a round spacing with at most ten intervals', () => {
    const ticks = rulerTicks({ fpsNum: 30, fpsDen: 1 }, 60e9)
    expect(ticks.map((t) => t.label)).toEqual([
      '00:00:00:00',
      '00:00:10:00',
      '00:00:20:00',
      '00:00:30:00',
      '00:00:40:00',
      '00:00:50:00',
      '00:01:00:00',
    ])
    expect(ticks[3]?.fraction).toBeCloseTo(0.5)
  })

  it('has one mark for an empty timeline', () => {
    expect(rulerTicks(undefined, 0)).toEqual([
      { at: 0, fraction: 0, label: '00:00:00:00' },
    ])
  })
})

describe('formatTimebase', () => {
  it('names the frame rate', () => {
    expect(formatTimebase(ntscDrop)).toBe('29.97 fps drop-frame')
    expect(formatTimebase({ fpsNum: 25, fpsDen: 1 })).toBe('25 fps')
    expect(formatTimebase(undefined)).toBe('No timebase')
  })
})
