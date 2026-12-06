import { describe, expect, it } from 'vitest'

import type { TargetInfo } from '@s4wave/sdk/prom/prom.pb.js'

import { suggestContext } from './expr-suggest.js'
import { PanelUnit, type Series } from '@s4wave/sdk/prom/prom.pb.js'

import {
  axisTicks,
  fillLevel,
  formatLabels,
  formatValue,
  niceTicks,
  seriesNames,
} from './prom-view.js'
import { targetAction, targetState } from './target-state.js'

describe('suggestContext', () => {
  it('reads metric and label positions and skips values', () => {
    const at = (expr: string) => suggestContext(expr, expr.length)
    expect(at('rate(node_cp')).toEqual({
      kind: 'metric',
      prefix: 'node_cp',
      start: 5,
    })
    expect(at('rate(node_cpu{mo')).toEqual({
      kind: 'label',
      metric: 'node_cpu',
      prefix: 'mo',
      start: 14,
    })
    expect(at('node_cpu{mode="idle", cp')).toMatchObject({
      kind: 'label',
      metric: 'node_cpu',
      prefix: 'cp',
    })
    expect(at('node_cpu{mode="id')).toEqual({ kind: 'none' })
    expect(at('node_cpu{mode=id')).toEqual({ kind: 'none' })
    expect(at('node_cpu{mode="a{b}"} + up')).toMatchObject({
      kind: 'metric',
      prefix: 'up',
    })
    expect(at('rate(x[5')).toEqual({ kind: 'none' })
  })
})

describe('targetState', () => {
  it('moves a silent writer to stale and a standby to waiting', () => {
    const scrapedMs = 1_000_000
    const info: TargetInfo = {
      meta: { scrape: { intervalMs: 15_000 } },
      status: {
        up: true,
        lastScrapeMs: BigInt(scrapedMs),
        devicePeerId: 'writer',
        commitWindowMs: 60_000,
      },
    }
    const fresh = scrapedMs + 10_000
    const silent = scrapedMs + 2 * 15_000 + 60_000 + 1

    expect(targetState(undefined, false, 'me', fresh)).toEqual({
      state: 'unapproved',
    })
    expect(targetState(info, false, 'me', fresh).state).toBe('up')
    expect(
      targetAction(targetState(info, false, 'me', fresh), false, true),
    ).toBe(null)

    const stale = targetState(info, false, 'me', silent)
    expect(stale.state).toBe('stale')
    expect(targetAction(stale, false, true)).toBe('take-over')
    expect(targetAction(stale, false, false)).toBe(null)

    // An approved Device that is not the writer is the standby.
    const standby = targetState(info, true, 'me', silent)
    expect(standby).toEqual({ state: 'waiting' })
    expect(targetAction(standby, true, true)).toBe('stop')
    // The writer itself going silent stays stale.
    expect(targetState(info, true, 'writer', silent).state).toBe('stale')
  })
})

describe('formatLabels', () => {
  it('quotes each value as a PromQL string', () => {
    // A backslash, a double quote and a newline are escaped, so the selector
    // parses back to the same values.
    const labels = {
      labels: [
        { name: 'path', value: 'C:\\logs' },
        { name: 'msg', value: 'say "hi"\nbye' },
      ],
    }
    expect(formatLabels(labels)).toBe(
      '{path="C:\\\\logs", msg="say \\"hi\\"\\nbye"}',
    )
    expect(
      seriesNames([
        { labels },
        { labels: { labels: [{ name: 'path', value: 'a"b' }] } },
      ]),
    ).toEqual(['C:\\logs', 'a"b'])
  })
})

// labeled builds a series with labels and no samples.
function labeled(labels: Record<string, string>): Series {
  return {
    labels: {
      labels: Object.entries(labels).map(([name, value]) => ({ name, value })),
    },
  }
}

describe('seriesNames', () => {
  it('names series by the values that differ, dropping repeats', () => {
    // instance repeats host on every series, as node_exporter labels do.
    expect(
      seriesNames([
        labeled({ host: 'forge', instance: 'forge', mountpoint: '/etc/ssh' }),
        labeled({ host: 'forge', instance: 'forge', mountpoint: '/mnt' }),
        labeled({ host: 'thumper', instance: 'thumper', mountpoint: '/mnt' }),
      ]),
    ).toEqual(['forge · /etc/ssh', 'forge · /mnt', 'thumper · /mnt'])
    // An instance that is the host with a port also repeats it.
    expect(
      seriesNames([
        labeled({ host: 'forge', instance: 'forge:9100' }),
        labeled({ host: 'thumper', instance: 'thumper:9100' }),
      ]),
    ).toEqual(['forge', 'thumper'])
    // Two ports on one host still tell the series apart.
    expect(
      seriesNames([
        labeled({ host: 'forge', instance: 'forge:9100' }),
        labeled({ host: 'forge', instance: 'forge:9101' }),
      ]),
    ).toEqual(['forge:9100', 'forge:9101'])
    expect(seriesNames([labeled({ __name__: 'up', job: 'node' })])).toEqual([
      'up',
    ])
  })
})

describe('axisTicks', () => {
  // covers reports whether ticks span lo to hi.
  const covers = (ticks: number[], lo: number, hi: number) =>
    ticks[0] <= lo && ticks[ticks.length - 1] >= hi

  it('covers every value with round steps', () => {
    // The old ticks stopped below the maximum and clipped these lines.
    expect(niceTicks(0, 85, 4)).toEqual([0, 25, 50, 75, 100])
    const gib = 1024 ** 3
    const mem = axisTicks(0, 8.04 * gib, PanelUnit.BYTES)
    expect(covers(mem, 0, 8.04 * gib)).toBe(true)
    expect(mem.map((v) => formatValue(v, PanelUnit.BYTES))).toEqual([
      '0 B',
      '2.5 GiB',
      '5 GiB',
      '7.5 GiB',
      '10 GiB',
    ])
    const net = axisTicks(0, 195 * 1024, PanelUnit.BYTES_PER_SECOND)
    expect(covers(net, 0, 195 * 1024)).toBe(true)
    expect(net.every((v) => (v / 1024) % 50 === 0)).toBe(true)
  })

  it('keeps a percentage within 100% and steps it by quarters', () => {
    expect(axisTicks(0, 82, PanelUnit.PERCENT)).toEqual([0, 25, 50, 75, 100])
    expect(axisTicks(0, 100, PanelUnit.PERCENT)).toEqual([0, 25, 50, 75, 100])
    expect(covers(axisTicks(-3, 40, PanelUnit.UNKNOWN), -3, 40)).toBe(true)
  })

  it('levels a gauge at 75% and 90%', () => {
    expect([74.9, 75, 89.9, 90, 94.1].map(fillLevel)).toEqual([
      'normal',
      'warn',
      'warn',
      'critical',
      'critical',
    ])
  })
})
