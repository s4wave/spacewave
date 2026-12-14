import { describe, expect, it } from 'vitest'

import { FrameLatencyRing } from './latency-stats.js'

describe('FrameLatencyRing', () => {
  it('computes p50/p95/p99/max and isolates keyframe vs delta decode latency', () => {
    const ring = new FrameLatencyRing(32)
    for (let i = 0; i < 20; i++) {
      const isKey = i % 10 === 0
      ring.record(
        1.5 + i * 0.1,
        3.0,
        isKey ? 28.0 : 2.0,
        6.0,
        isKey ? 34.0 : 8.0,
        1000 + i * 16.6,
        isKey,
      )
    }
    const snap = ring.snapshot()
    expect(snap.frames).toBe(20)
    expect(snap.keyframes).toBe(2)
    expect(snap.deltas).toBe(18)
    expect(snap.stallsOver50ms).toBe(0)
    expect(snap.keyframeDecodeMs.p50).toBe(28)
    expect(snap.deltaDecodeMs.p50).toBe(2)
    expect(snap.presentMs.p50).toBe(6)
    expect(snap.interFrameMs.count).toBe(19)
    expect(snap.interFrameMs.p50).toBeCloseTo(16.6, 1)

    ring.reset()
    expect(ring.snapshot().frames).toBe(0)
  })

  it('wraps around capacity and counts inter-frame stalls over 50 ms', () => {
    const ring = new FrameLatencyRing(16)
    let ts = 0
    for (let i = 0; i < 24; i++) {
      ts += i === 20 ? 75 : 16
      ring.record(1, -1, 2, 4, 6, ts, false)
    }
    const snap = ring.snapshot()
    expect(snap.frames).toBe(16)
    expect(snap.stallsOver50ms).toBe(1)
    expect(snap.encodeMs.count).toBe(0)
    expect(snap.interFrameMs.max).toBe(75)
  })
})
