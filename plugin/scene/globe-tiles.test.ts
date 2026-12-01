import { afterEach, describe, expect, it, vi } from 'vitest'

import { GlobeRefusal } from '@s4wave/sdk/session/spacewave-session.pb.js'

import { GLOBE_ROOT, globeTileURL, GlobeTilesPlugin } from './globe-tiles.js'
import {
  initialGround,
  reduceGround,
  type GlobeSession,
  type GroundEvent,
  type GroundState,
} from './scene-viewer-state.js'
import { globeAnswer } from './use-globe-ground.js'

// root is a provider root tileset whose first content names session s1.
const root = {
  root: {
    children: [
      { content: { uri: '/v1/3dtiles/datasets/CgA/files/a.json?session=s1' } },
    ],
  },
}

const session: GlobeSession = {
  root: new TextEncoder().encode(JSON.stringify(root)),
  tilesUrl: 'https://cloud.example/api/globe/tiles/',
  ticket: 't1',
  expiresAt: 1000,
}

describe('globeTileURL', () => {
  it('reads a tile through the tile route with the ticket and no key', () => {
    const url = globeTileURL(
      'https://tile.googleapis.com/v1/3dtiles/datasets/CgA/files/b.glb?key=k',
      session,
      's1',
    )
    expect(url).toBe(
      'https://cloud.example/api/globe/tiles/v1/3dtiles/datasets/CgA/files/b.glb?session=s1&ticket=t1',
    )
  })

  it('reads nothing outside the provider datasets', () => {
    for (const url of [
      GLOBE_ROOT,
      'http://tile.googleapis.com/v1/3dtiles/datasets/a.glb',
      'https://evil.example/v1/3dtiles/datasets/a.glb',
      'not a url',
    ]) {
      expect(globeTileURL(url, session, 's1')).toBeNull()
    }
  })
})

describe('GlobeTilesPlugin', () => {
  afterEach(() => vi.unstubAllGlobals())

  it('answers the root from the session and stops at expiry', async () => {
    const fetch = vi.fn(() => Promise.resolve(new Response('tile')))
    vi.stubGlobal('fetch', fetch)
    let now = 0
    const plugin = new GlobeTilesPlugin(session, () => now)

    // The billed root is never requested, and each answer is a fresh copy.
    const first = await plugin.fetchData(GLOBE_ROOT)
    expect(first).toEqual(root)
    expect(await plugin.fetchData(GLOBE_ROOT)).not.toBe(first)
    await plugin.fetchData(
      'https://tile.googleapis.com/v1/3dtiles/datasets/CgA/files/c.glb',
    )
    expect(fetch).toHaveBeenCalledTimes(1)
    expect(fetch).toHaveBeenCalledWith(
      'https://cloud.example/api/globe/tiles/v1/3dtiles/datasets/CgA/files/c.glb?session=s1&ticket=t1',
      { credentials: 'omit' },
    )

    now = session.expiresAt
    await expect(
      plugin.fetchData(
        'https://tile.googleapis.com/v1/3dtiles/datasets/CgA/files/d.glb',
      ),
    ).rejects.toThrow('ended')
    expect(fetch).toHaveBeenCalledTimes(1)
  })
})

// run applies events to the ground from its initial state.
function run(...events: GroundEvent[]): GroundState {
  return events.reduce(reduceGround, initialGround)
}

describe('reduceGround', () => {
  const opened = { type: 'opened', attempt: 1, session } as const

  it('ignores an answer to a request the anchor replaced', () => {
    const ground = run(
      { type: 'anchored', anchored: true },
      { type: 'anchored', anchored: false },
      { type: 'anchored', anchored: true },
      { type: 'refused', attempt: 2, reason: 'denied' },
    )
    expect(ground).toEqual({ kind: 'opening', attempt: 1, session: null })
  })

  it('keeps the drawn tiles through Reopen and drops them on a refusal', () => {
    const ended = run(
      { type: 'anchored', anchored: true },
      opened,
      { type: 'expired', attempt: 1 },
    )
    expect(ended).toEqual({ kind: 'expired', attempt: 1, session })
    const reopened = reduceGround(ended, { type: 'reopen' })
    expect(reopened).toEqual({ kind: 'opening', attempt: 2, session })
    expect(
      reduceGround(reopened, { type: 'refused', attempt: 2, reason: 'denied' }),
    ).toEqual({ kind: 'none', attempt: 2, reason: 'denied' })
  })
})

describe('globeAnswer', () => {
  it('waits for the named time, or the next UTC day, on a spent allowance', () => {
    const refused = (retryAtMs: bigint) => ({
      state: {
        case: 'refused' as const,
        value: { reason: GlobeRefusal.ALLOWANCE, retryAtMs },
      },
    })
    expect(globeAnswer(refused(5000n), 3, 1000)).toEqual({
      type: 'limited',
      attempt: 3,
      retryAt: 5000,
    })
    expect(globeAnswer(refused(0n), 3, 1000)).toEqual({
      type: 'limited',
      attempt: 3,
      retryAt: 24 * 60 * 60 * 1000,
    })
  })
})
