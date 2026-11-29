import { describe, expect, it } from 'vitest'

import { ChunkEncoding } from '@s4wave/core/timeseries/timeseries.pb.js'
import type { WatchSegmentsResponse } from '@s4wave/sdk/timeseries/timeseries.pb.js'

import { SceneHistory, decodeFitted } from './pose-history.js'

// fitted encodes knots as the Go fitter does: a float64 quantum, then a
// uvarint time delta and a uvarint value word per knot. A NaN value is a gap.
function fitted(quantum: number, minTime: number, knots: [number, number][]) {
  const out: number[] = []
  const head = new DataView(new ArrayBuffer(8))
  head.setFloat64(0, quantum, true)
  out.push(...new Uint8Array(head.buffer))
  const uvarint = (v: number) => {
    while (v >= 0x80) {
      out.push((v % 0x80) | 0x80)
      v = Math.floor(v / 0x80)
    }
    out.push(v)
  }
  let t = minTime
  let q = 0
  for (const [kt, kv] of knots) {
    uvarint(kt - t)
    t = kt
    if (Number.isNaN(kv)) {
      uvarint(1)
      continue
    }
    const kq = Math.round(kv / quantum)
    const d = kq - q
    q = kq
    uvarint((d >= 0 ? d * 2 : -d * 2 - 1) * 2)
  }
  return {
    encoding: ChunkEncoding.FITTED,
    minTime: BigInt(minTime),
    maxTime: BigInt(t),
    data: new Uint8Array(out),
  }
}

describe('decodeFitted', () => {
  it('reads values, negative deltas, gaps and long time deltas', () => {
    const knots: [number, number][] = [
      [1000, 0.5],
      [1010, -0.25],
      [1020, NaN],
      [301020, 2],
    ]
    const out = { times: [] as number[], values: [] as number[] }
    decodeFitted(fitted(0.001, 1000, knots), out, -Infinity)
    expect(out.times).toEqual([1000, 1010, 1020, 301020])
    expect(out.values[0]).toBeCloseTo(0.5, 9)
    expect(out.values[1]).toBeCloseTo(-0.25, 9)
    expect(out.values[2]).toBeNaN()
    expect(out.values[3]).toBeCloseTo(2, 9)
  })

  it('skips knots at or before after', () => {
    const out = { times: [] as number[], values: [] as number[] }
    decodeFitted(
      fitted(0.01, 0, [
        [0, 1],
        [10, 2],
        [20, 3],
      ]),
      out,
      10,
    )
    expect(out.times).toEqual([20])
    expect(out.values[0]).toBeCloseTo(3, 9)
  })
})

// response builds a watch response holding one frame's x series and a fixed
// identity orientation, so every component shares the x series' knot times.
function response(
  knots: [number, number][],
  through: number,
  named = true,
): WatchSegmentsResponse {
  const values: Record<string, number> = { qx: 0, qy: 0, qz: 0, qw: 1 }
  const names = ['x', 'y', 'z', 'qx', 'qy', 'qz', 'qw']
  return {
    series: named
      ? names.map((component, i) => ({
          series: BigInt(i),
          labels: {
            labels: [
              { name: 'component', value: component },
              { name: 'frame', value: 'cam' },
            ],
          },
        }))
      : [],
    segments: [
      {
        series: names.map((component, i) => ({
          series: BigInt(i),
          chunks: [
            fitted(
              0.0001,
              knots[0][0],
              knots.map(([t, x]) => [
                t,
                Number.isNaN(x)
                  ? NaN
                  : component === 'x'
                    ? x
                    : (values[component] ?? 0),
              ]),
            ),
          ],
        })),
      },
    ],
    through: BigInt(through),
  }
}

describe('SceneHistory', () => {
  it('interpolates, holds, and shows gaps and the end as no pose', () => {
    const h = new SceneHistory()
    expect(h.state()).toBe('idle')
    h.open('rec')
    expect(h.state()).toBe('loading')
    h.apply(
      'rec',
      response(
        [
          [0, 0],
          [100, 1],
          [200, NaN],
          [400, 2],
        ],
        500,
      ),
    )
    expect(h.at('rec', 'cam', -1)).toBeUndefined()
    expect(h.at('rec', 'cam', 50)?.position?.x).toBeCloseTo(0.5, 6)
    expect(h.at('rec', 'cam', 50)?.orientation?.w).toBeCloseTo(1, 6)
    expect(h.at('rec', 'cam', 150)?.position?.x).toBeCloseTo(1, 6)
    expect(h.at('rec', 'cam', 300)).toBeUndefined()
    expect(h.at('rec', 'cam', 450)?.position?.x).toBeCloseTo(2, 6)
    expect(h.at('rec', 'cam', 501)).toBeUndefined()
    expect(h.at('rec', 'other', 50)).toBeUndefined()
    expect(h.spans()).toEqual([
      { from: 0, to: 200 },
      { from: 400, to: 500 },
    ])
    expect(h.state()).toBe('ready')
    expect(h.at(undefined, 'cam', 50)).toBeUndefined()
    h.fail('rec', 'refused')
    expect(h.state()).toEqual({ failed: 'refused' })
    expect(h.at('rec', 'cam', 50)).toBeUndefined()
  })

  it('appends later responses without repeating knots', () => {
    const h = new SceneHistory()
    let calls = 0
    h.subscribe(() => calls++)
    h.apply(
      'rec',
      response(
        [
          [0, 0],
          [100, 1],
        ],
        100,
      ),
    )
    h.apply(
      'rec',
      response(
        [
          [100, 1],
          [200, 3],
        ],
        200,
        false,
      ),
    )
    expect(calls).toBe(2)
    expect(h.getVersion()).toBe(2)
    expect(h.at('rec', 'cam', 150)?.position?.x).toBeCloseTo(2, 6)
    expect(h.spans()).toEqual([{ from: 0, to: 200 }])
  })
})
