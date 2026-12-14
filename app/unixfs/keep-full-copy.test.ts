import { describe, expect, it } from 'vitest'

import {
  failedKeepFullCopy,
  keepFullCopyApplies,
  keepFullCopyHint,
  keepFullCopyIdle,
  pressKeepFullCopy,
  savedKeepFullCopy,
  shownKeepFullCopy,
  type KeepFullCopyAction,
  type KeepFullCopyState,
} from './keep-full-copy.js'

const actions: KeepFullCopyAction[] = ['keepOn', 'keepOff', 'retry']

// key names a state for the explored set.
function key(s: KeepFullCopyState) {
  return `${s.keep}/${s.sw}/${s.target}`
}

// next lists every step KeepFullCopy.tla takes from s, with both faults on:
// a shown press or Retry, the write landing or failing, and another session
// flipping the stored value.
function next(s: KeepFullCopyState): KeepFullCopyState[] {
  const out: KeepFullCopyState[] = []
  for (const a of actions) {
    const pressed = pressKeepFullCopy(s, a)
    if (pressed) out.push(pressed)
  }
  if (s.sw === 'saving') {
    out.push(savedKeepFullCopy(s), failedKeepFullCopy(s))
  }
  out.push({ ...s, keep: !s.keep })
  return out
}

// explore returns every state reachable from the spec's Init.
function explore(): KeepFullCopyState[] {
  const init = keepFullCopyIdle(false)
  const seen = new Map([[key(init), init]])
  const queue = [init]
  while (queue.length) {
    const s = queue.shift()!
    for (const t of next(s)) {
      if (seen.has(key(t))) continue
      seen.set(key(t), t)
      queue.push(t)
    }
  }
  return [...seen.values()]
}

describe('keep-full-copy model', () => {
  const states = explore()

  it('reaches the states KeepFullCopy.tla reaches', () => {
    // keep x target for idle and failed, and both targets while saving.
    expect(states).toHaveLength(12)
  })

  it('shows one value at a time and offers nothing while saving', () => {
    for (const s of states) {
      const shown = shownKeepFullCopy(s)
      expect(shown.includes('keepOn') && shown.includes('keepOff')).toBe(false)
      if (s.sw === 'saving') expect(shown).toEqual([])
    }
  })

  it('shows the stored value outside a write, also after a failure', () => {
    for (const s of states) {
      if (s.sw === 'saving') continue
      const flips = shownKeepFullCopy(s).filter((a) => a !== 'retry')
      expect(flips).toEqual([s.keep ? 'keepOff' : 'keepOn'])
    }
  })

  it('makes every shown action work and refuses the rest', () => {
    for (const s of states) {
      const shown = shownKeepFullCopy(s)
      for (const a of actions) {
        const pressed = pressKeepFullCopy(s, a)
        if (!shown.includes(a)) {
          expect(pressed).toBeNull()
          continue
        }
        expect(pressed?.sw).toBe('saving')
        expect(keepFullCopyHint(pressed!)).not.toBe(keepFullCopyHint(s))
      }
    }
  })

  it('leaves nobody stuck: every state offers a press or settles', () => {
    for (const s of states) {
      const settles = s.sw === 'saving'
      expect(settles || shownKeepFullCopy(s).length > 0).toBe(true)
    }
  })

  it('saves the requested value and retries the failed one', () => {
    const on = pressKeepFullCopy(keepFullCopyIdle(false), 'keepOn')!
    expect(on).toEqual({ keep: false, sw: 'saving', target: true })
    expect(savedKeepFullCopy(on)).toEqual({
      keep: true,
      sw: 'idle',
      target: true,
    })
    const failed = failedKeepFullCopy(on)
    expect(failed).toEqual({ keep: false, sw: 'failed', target: true })
    expect(pressKeepFullCopy(failed, 'retry')).toEqual(on)
  })

  it('lets a pending write land after another session, last writer wins', () => {
    const on = pressKeepFullCopy(keepFullCopyIdle(false), 'keepOn')!
    const other = { ...on, keep: true }
    expect(savedKeepFullCopy({ ...other, keep: false }).keep).toBe(true)
    expect(savedKeepFullCopy(other)).toEqual({
      keep: true,
      sw: 'idle',
      target: true,
    })
  })

  it('names each state in plain words', () => {
    const off = keepFullCopyIdle(false)
    expect(keepFullCopyHint(off)).toBe('This Device fetches files when opened')
    expect(keepFullCopyHint(keepFullCopyIdle(true))).toBe(
      'This Device keeps a full copy',
    )
    const on = pressKeepFullCopy(off, 'keepOn')!
    expect(keepFullCopyHint(on)).toBe('Turning on')
    expect(
      keepFullCopyHint(pressKeepFullCopy(keepFullCopyIdle(true), 'keepOff')!),
    ).toBe('Turning off')
    expect(keepFullCopyHint(failedKeepFullCopy(on))).toBe(
      'Could not save the setting',
    )
  })
})

describe('keepFullCopyApplies', () => {
  it('applies on a local account that replicates the Space', () => {
    const base = { providerId: 'local', linker: false }
    expect(keepFullCopyApplies({ ...base, source: 'created' })).toBe(true)
    expect(keepFullCopyApplies({ ...base, source: '' })).toBe(true)
  })

  it('does not apply to a joined Space, the linker, a cloud session or a loading list', () => {
    expect(
      keepFullCopyApplies({
        providerId: 'local',
        linker: false,
        source: 'shared',
      }),
    ).toBe(false)
    expect(
      keepFullCopyApplies({
        providerId: 'local',
        linker: true,
        source: 'created',
      }),
    ).toBe(false)
    expect(
      keepFullCopyApplies({
        providerId: 'spacewave',
        linker: false,
        source: 'created',
      }),
    ).toBe(false)
    expect(
      keepFullCopyApplies({
        providerId: 'local',
        linker: false,
        source: undefined,
      }),
    ).toBe(false)
  })
})
