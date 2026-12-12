import type React from 'react'

import {
  BaseLayoutContext,
  type BaseLayoutContextValue,
} from './base-layout-context.js'

export type { BaseLayoutContextValue } from './base-layout-context.js'

export interface BaseLayoutContextProviderProps extends BaseLayoutContextValue {
  children: React.ReactNode
}

export function BaseLayoutContextProvider({
  children,
  ...value
}: BaseLayoutContextProviderProps) {
  return (
    <BaseLayoutContext.Provider value={value}>
      {children}
    </BaseLayoutContext.Provider>
  )
}
