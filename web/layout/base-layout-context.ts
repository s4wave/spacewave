import { createContext, use } from 'react'
import type { IJsonModel } from '@aptre/flex-layout'

// BaseLayoutContextValue defines the shape of BaseLayoutContext.
export interface BaseLayoutContextValue {
  // onModelChange is a hook to override the model after a change is made.
  // Returning undefined or null cancels the change entirely.
  onModelChange?: (before: IJsonModel, after: IJsonModel) => IJsonModel | null
}

// BaseLayoutContext carries optional layout model change hooks.
export const BaseLayoutContext = createContext<
  BaseLayoutContextValue | undefined
>(undefined)

// useBaseLayoutContext returns the active BaseLayoutContextValue if provided.
export function useBaseLayoutContext(): BaseLayoutContextValue | undefined {
  return use(BaseLayoutContext)
}
