import { describe, expect, it } from 'vitest'

import {
  chosenDevice,
  makeSplatReducer,
  splatName,
  type MakeSplatAction,
  type MakeSplatState,
} from './MakeSplatDialog.js'

const initial: MakeSplatState = {
  deviceKey: '',
  name: 'room',
  start: { kind: 'idle' },
}

function run(...actions: MakeSplatAction[]): MakeSplatState {
  return actions.reduce(makeSplatReducer, initial)
}

// The paths MakeSplat.tla checks, replayed against the dialog's reducer.
describe('makeSplatReducer', () => {
  it('unchooses a Device that loses its card', () => {
    const state = run({ type: 'choose', key: 'device/gpu' })
    const gpu = (cards: number) => ({ 'device/gpu': { label: 'GPU', cards } })
    expect(chosenDevice(state, gpu(1))).toBe('device/gpu')
    expect(chosenDevice(state, gpu(0))).toBe('')
  })

  it('lets a refused start change the name and start again', () => {
    const state = run(
      { type: 'choose', key: 'device/gpu' },
      { type: 'start' },
      { type: 'refused', message: 'taken' },
      { type: 'rename', name: 'room-2' },
      { type: 'start' },
    )
    expect(state.name).toBe('room-2')
    expect(state.start).toEqual({ kind: 'applying' })
  })

  it('retries only the approval once the op applied', () => {
    const unapproved = run(
      { type: 'choose', key: 'device/gpu' },
      { type: 'start' },
      { type: 'applied', runKey: 'flowgraph-run/room' },
      { type: 'unapproved', message: 'offline' },
    )
    expect(makeSplatReducer(unapproved, { type: 'start' })).toBe(unapproved)
    expect(makeSplatReducer(unapproved, { type: 'approve' }).start).toEqual({
      kind: 'approving',
      runKey: 'flowgraph-run/room',
    })
  })
})

describe('splatName', () => {
  it('derives one key segment from the file name', () => {
    expect(splatName('/videos/My Room.MOV')).toBe('my-room')
  })
})
