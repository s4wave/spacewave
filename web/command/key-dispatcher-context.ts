import { createContext, use } from 'react'

import type { KeybindingConflict } from './KeybindingResolver.js'

export type KeyDispatcherMode = 'idle' | 'prefix'

export interface KeyDispatcherContinuation {
  key: string
  remainingKeys?: string[]
  label?: string
  commandId?: string
  conflict?: boolean
}

export interface KeyDispatcherPrefixState {
  mode: KeyDispatcherMode
  activePath: string[]
  continuations: KeyDispatcherContinuation[]
  conflicts: KeybindingConflict[]
  query?: string
  selectedIndex?: number
  whichKeyDelayMs: number
  // chooser is set when the panel is open because several commands tie on
  // the key just pressed. The person picks one; the hint delay does not apply.
  chooser?: boolean
}

// idlePrefixState is the default key dispatcher state when no prefix is active.
export const idlePrefixState: KeyDispatcherPrefixState = {
  mode: 'idle',
  activePath: [],
  continuations: [],
  conflicts: [],
  query: '',
  selectedIndex: 0,
  whichKeyDelayMs: 0,
}

// KeyDispatcherContext carries the current prefix key dispatcher state.
export const KeyDispatcherContext =
  createContext<KeyDispatcherPrefixState>(idlePrefixState)

// useKeyDispatcherState returns the active key dispatcher prefix state.
export function useKeyDispatcherState(): KeyDispatcherPrefixState {
  return use(KeyDispatcherContext)
}
