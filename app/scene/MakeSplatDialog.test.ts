import { describe, expect, it } from 'vitest'

import { type MakeSplatAction, type MakeSplatState } from './MakeSplatDialog.js'
import {
  chosenDevice,
  makeSplatReducer,
  splatName,
} from './make-splat-state.js'
import { sourceKind } from './source-kind.js'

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
  it('unchooses a Device that can no longer run the file', () => {
    const state = run({ type: 'choose', key: 'device/gpu' })
    const gpu = (worker: boolean, cards: number) => ({
      'device/gpu': { label: 'GPU', worker, cards },
    })
    expect(chosenDevice(state, 'video', gpu(true, 1))).toBe('device/gpu')
    expect(chosenDevice(state, 'video', gpu(true, 0))).toBe('')
    expect(chosenDevice(state, 'splat', gpu(true, 0))).toBe('device/gpu')
    expect(chosenDevice(state, 'splat', gpu(false, 0))).toBe('')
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
    expect(splatName('/scans/Room.spz')).toBe('room')
  })
})

describe('sourceKind', () => {
  it('tells a splat file from a video', () => {
    expect(sourceKind('room.MP4')).toBe('video')
    expect(sourceKind('room.SPZ')).toBe('splat')
    expect(sourceKind('room.compressed.ply')).toBe('splat')
    expect(sourceKind('notes.txt')).toBeNull()
  })
})
