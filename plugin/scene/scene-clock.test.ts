import { describe, expect, it } from 'vitest'

import { clockTime, reduceClock, type Clock } from './scene-clock.js'

describe('reduceClock', () => {
  it('scrubs, plays from the shown time, pauses, ends, and goes live', () => {
    const live: Clock = { kind: 'live' }
    let c = reduceClock(live, { kind: 'scrub', at: 1000 }, 0)
    expect(c).toEqual({ kind: 'paused', at: 1000 })
    expect(reduceClock(live, { kind: 'pause' }, 0)).toBe(live)

    c = reduceClock(c, { kind: 'play', at: 5000 }, 10)
    expect(c).toEqual({ kind: 'playing', from: 1000, since: 10 })
    expect(clockTime(c, 260)).toBe(1250)

    const scrubbed = reduceClock(c, { kind: 'scrub', at: 3000 }, 300)
    expect(scrubbed).toEqual({ kind: 'playing', from: 3000, since: 300 })

    const paused = reduceClock(scrubbed, { kind: 'pause' }, 400)
    expect(paused).toEqual({ kind: 'paused', at: 3100 })
    expect(reduceClock(paused, { kind: 'end', at: 9000 }, 500)).toBe(paused)

    const ended = reduceClock(scrubbed, { kind: 'end', at: 3050 }, 350)
    expect(ended).toEqual({ kind: 'paused', at: 3050 })

    expect(reduceClock(ended, { kind: 'live' }, 600)).toEqual(live)
    expect(clockTime(live, 600)).toBeUndefined()
  })
})
