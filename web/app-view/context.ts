import { createContext, useContext } from 'react'

import type { AppDeclarationData } from '../../sdk/app/index.js'
import type { AppSource } from '../../sdk/sync/app.js'
import { SyncError } from '../../sdk/sync/errors.js'
import type { Schema } from '../../sdk/sync/schema.js'
import type { ReadStore } from './read-store.js'

/** MutationNotice describes a refused mutation displayed by the frame. */
export interface MutationNotice {
  readonly id: symbol
  readonly message: string
  readonly retry: () => void
}

/** AppViewContextValue provides the frame's live source, read store, and notice sink to hooks. */
export interface AppViewContextValue {
  readonly declaration: AppDeclarationData
  readonly source: AppSource<Schema>
  readonly readStore: ReadStore
  readonly refreshing: boolean
  readonly setSlotRefreshing: (slot: symbol, refreshing: boolean) => void
  readonly reportMutationNotice: (notice: MutationNotice) => void
  readonly clearMutationNotice: (id: symbol) => void
}

/** AppViewContext connects Space app hooks to their enclosing SpaceAppFrame. */
export const AppViewContext = createContext<AppViewContextValue | null>(null)

/** useAppViewContext returns the enclosing frame's context or throws outside defineView. */
export function useAppViewContext(): AppViewContextValue {
  const value = useContext(AppViewContext)
  if (!value) {
    throw new SyncError(
      'UNAVAILABLE',
      'Space app hooks must run inside a view exported with defineView',
    )
  }
  return value
}
