import { describe, expect, it } from 'vitest'

import type { SkiffOSWorkspace } from '@go/github.com/s4wave/spacewave/os/workspace/workspace.pb.js'

import {
  checkDownloads,
  clearDownloads,
  downloadsSource,
  downloadsText,
  setDownloads,
  validDownloadsKey,
  type DownloadsCheck,
} from './downloads-pin.js'
import type { Listing, PinOption, SourceOption } from './project-sources.js'

const root = 'aa'.repeat(34)
const newer = 'bb'.repeat(34)
const base: SkiffOSWorkspace = {
  name: 'Lab VM',
  board: 'intel/x64',
  skiffosSourceKey: 'git/skiffos',
  skiffosRevision: '0123456789abcdef0123456789abcdef01234567',
  buildrootRevision: 'fedcba9876543210fedcba9876543210fedcba98',
  packageTrees: ['pkg/extra'],
}
const pinned = setDownloads(base, { key: 'fs/dl', revision: root })
const sources: Listing<SourceOption> = {
  state: 'loaded',
  items: [
    { key: 'fs/dl', kind: 'unixfs' },
    { key: 'git/skiffos', kind: 'repo' },
  ],
}
const at = (pin: string): Listing<PinOption> => ({
  state: 'loaded',
  items: [{ pin, label: 'Current contents' }],
})
const none: Listing<PinOption> = { state: 'loaded', items: [] }

function problem(c: DownloadsCheck) {
  return c.kind === 'problem' ? c.problem : c.kind
}

describe('downloads pin edits', () => {
  it('sets both fields and keeps every other pin', () => {
    expect(pinned).toEqual({
      ...base,
      downloadsSourceKey: 'fs/dl',
      downloadsRevision: root,
    })
  })
  it('clears both fields and keeps every other pin', () => {
    const cleared = clearDownloads(pinned)
    expect(cleared.downloadsSourceKey).toBeUndefined()
    expect(cleared.downloadsRevision).toBeUndefined()
    expect({ ...cleared, downloadsSourceKey: undefined }).toEqual({
      ...base,
      downloadsSourceKey: undefined,
      downloadsRevision: undefined,
    })
    expect(checkDownloads(cleared, sources, none)).toEqual({ kind: 'none' })
  })
})

describe('validDownloadsKey', () => {
  it.each(['fs/dl', 'dl', 'a/b.c/d'])('accepts %s', (k) => {
    expect(validDownloadsKey(k)).toBe(true)
  })
  it.each([
    '',
    '  ',
    '/home/me/dl',
    '~/dl',
    './dl',
    '.dl',
    'C:/dl',
    'file:dl',
    'https://example.com/dl',
    'fs/../dl',
    'fs//dl',
    'fs/dl/',
    'fs\\dl',
  ])('refuses %j', (k) => {
    expect(validDownloadsKey(k)).toBe(false)
  })
})

describe('checkDownloads', () => {
  it('is ready only when the folder root equals the pin', () => {
    expect(checkDownloads(pinned, sources, at(root)).kind).toBe('ready')
    const c = checkDownloads(pinned, sources, at(newer))
    expect(c).toMatchObject({
      kind: 'problem',
      problem: 'changed',
      current: newer,
    })
    expect(downloadsText(c)).toContain('Pin its current contents')
  })
  it('names each refusal the Worker would send', () => {
    const ws = (key: string, revision: string) =>
      setDownloads(base, { key, revision })
    expect(problem(checkDownloads(ws('', root), sources, none))).toBe('noKey')
    expect(problem(checkDownloads(ws('/srv/dl', root), sources, none))).toBe(
      'hostPath',
    )
    expect(problem(checkDownloads(ws('fs/gone', root), sources, none))).toBe(
      'notFound',
    )
    expect(
      problem(checkDownloads(ws('git/skiffos', root), sources, none)),
    ).toBe('notFolder')
    expect(problem(checkDownloads(ws('fs/dl', root), sources, none))).toBe(
      'empty',
    )
    const unpinned = checkDownloads(ws('fs/dl', ''), sources, at(root))
    expect(unpinned).toMatchObject({ problem: 'noRevision', current: root })
  })
  it('waits for or reports the Space reads', () => {
    const retry = () => {}
    expect(checkDownloads(pinned, { state: 'loading' }, none).kind).toBe(
      'checking',
    )
    expect(checkDownloads(pinned, sources, { state: 'loading' }).kind).toBe(
      'checking',
    )
    expect(
      checkDownloads(
        pinned,
        { state: 'failed', message: 'offline', retry },
        none,
      ),
    ).toMatchObject({ kind: 'unreadable', message: 'offline', retry })
  })
  it('reads the saved folder only when the Space lists it as UnixFS', () => {
    expect(downloadsSource(pinned, sources)).toEqual({
      key: 'fs/dl',
      kind: 'unixfs',
    })
    expect(
      downloadsSource(
        setDownloads(base, { key: 'git/skiffos', revision: root }),
        sources,
      ),
    ).toBeUndefined()
    expect(downloadsSource(base, sources)).toBeUndefined()
  })
  it('never reports ready for a pin that differs from the current root', () => {
    const lists: Listing<SourceOption>[] = [
      { state: 'loading' },
      { state: 'failed', message: 'x' },
      sources,
      { state: 'loaded', items: [] },
    ]
    const roots: Listing<PinOption>[] = [
      { state: 'loading' },
      { state: 'failed', message: 'x' },
      none,
      at(root),
      at(newer),
    ]
    for (const key of ['', 'fs/dl', 'git/skiffos', '/abs', 'fs/gone'])
      for (const revision of ['', root, newer])
        for (const s of lists)
          for (const r of roots) {
            const ws = setDownloads(base, { key, revision })
            const c = checkDownloads(ws, s, r)
            const ready =
              c.kind === 'ready' &&
              r.state === 'loaded' &&
              r.items[0]?.pin === revision &&
              key === 'fs/dl'
            expect(c.kind !== 'ready' || ready).toBe(true)
            expect(downloadsText(c)).not.toBe('')
          }
  })
})
