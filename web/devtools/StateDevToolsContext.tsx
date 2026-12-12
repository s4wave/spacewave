import type { ReactNode } from 'react'
import { StateAtomRegistryProvider } from '@s4wave/web/state/StateAtomRegistry.js'

export type {
  StateAtomEntry,
  StateDevToolsContextValue,
} from './state-devtools-context.js'

// StateDevToolsProvider provides state atom tracking for DevTools.
export function StateDevToolsProvider({ children }: { children: ReactNode }) {
  return (
    <StateAtomRegistryProvider enabled={true}>
      {children}
    </StateAtomRegistryProvider>
  )
}
