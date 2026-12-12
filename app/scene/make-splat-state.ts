import { getUnixFSBaseName } from '@s4wave/sdk/unixfs/path.js'

import type { SourceKind } from './source-kind.js'
import type { WorkerDevice } from './worker-devices.js'

/**
 * MakeSplatStart is the start of the capture, as MakeSplat.tla names it:
 * idle until Start, applying the op, refused by it, approving the run's
 * process binding, unapproved when that failed, or started.
 */
export type MakeSplatStart =
  | { kind: 'idle' }
  | { kind: 'applying' }
  | { kind: 'refused'; message: string }
  | { kind: 'approving'; runKey: string }
  | { kind: 'unapproved'; runKey: string; message: string }
  | { kind: 'started' }

/**
 * MakeSplatState holds the person's choice and the start. The Devices come
 * from their watch, not this state, so chosenDevice drops a choice whose
 * Device can no longer run the file.
 */
export interface MakeSplatState {
  deviceKey: string
  name: string
  start: MakeSplatStart
}

export type MakeSplatAction =
  | { type: 'choose'; key: string }
  | { type: 'rename'; name: string }
  | { type: 'start' }
  | { type: 'applied'; runKey: string }
  | { type: 'refused'; message: string }
  | { type: 'approve' }
  | { type: 'approved' }
  | { type: 'unapproved'; message: string }

// editable reports whether the person may still change the choice and start.
export function editable(start: MakeSplatStart): boolean {
  return start.kind === 'idle' || start.kind === 'refused'
}

/** makeSplatReducer moves the dialog between the states MakeSplat.tla checks. */
export function makeSplatReducer(
  state: MakeSplatState,
  action: MakeSplatAction,
): MakeSplatState {
  switch (action.type) {
    case 'choose':
      if (!editable(state.start)) return state
      return { ...state, deviceKey: action.key }
    case 'rename':
      if (!editable(state.start)) return state
      return { ...state, name: action.name }
    case 'start':
      if (!editable(state.start)) return state
      return { ...state, start: { kind: 'applying' } }
    case 'applied':
      return { ...state, start: { kind: 'approving', runKey: action.runKey } }
    case 'refused':
      return { ...state, start: { kind: 'refused', message: action.message } }
    case 'approve':
      if (state.start.kind !== 'unapproved') return state
      return {
        ...state,
        start: { kind: 'approving', runKey: state.start.runKey },
      }
    case 'approved':
      return { ...state, start: { kind: 'started' } }
    case 'unapproved':
      if (state.start.kind !== 'approving') return state
      return {
        ...state,
        start: {
          kind: 'unapproved',
          runKey: state.start.runKey,
          message: action.message,
        },
      }
  }
}

/** splatName derives a name of one key segment from the file's name. */
export function splatName(path: string): string {
  const base = getUnixFSBaseName(path).replace(/\.[^.]*$/, '')
  return base
    .toLowerCase()
    .replace(/[^a-z0-9_-]+/g, '-')
    .replace(/^-+|-+$/g, '')
}

/** validSplatName reports whether the op accepts name as one key segment. */
export function validSplatName(name: string): boolean {
  return name !== '' && !name.includes('/')
}

/**
 * runsKind reports whether the Device can run the file: a video trains on a
 * graphics card, and a splat file tiles on any Forge Worker.
 */
export function runsKind(
  kind: SourceKind,
  device: WorkerDevice | undefined,
): boolean {
  if (!device) return false
  return kind === 'video' ? device.cards > 0 : device.worker
}

/** chosenDevice returns the chosen key while its Device can run the file. */
export function chosenDevice(
  state: MakeSplatState,
  kind: SourceKind,
  devices: Record<string, WorkerDevice>,
): string {
  return runsKind(kind, devices[state.deviceKey]) ? state.deviceKey : ''
}
