import { createContext, use, useCallback, useSyncExternalStore } from 'react'

export interface InspectableStateAtom {
  get(): unknown
  subscribe(callback: () => void): () => void
}

export type StateAtomScope = 'local' | 'persistent'

export interface StateAtomEntry {
  id: string
  name: string
  scope: StateAtomScope
  atom: InspectableStateAtom
}

export interface StateAtomRegistryContextValue {
  registerAtom: (
    id: string,
    name: string,
    scope: StateAtomScope,
    atom: InspectableStateAtom,
  ) => void
  unregisterAtom: (id: string) => void
  subscribe: (callback: () => void) => () => void
  subscribeSelectedAtom: (callback: () => void) => () => void
  getAtoms: () => Map<string, StateAtomEntry>
  getSelectedAtomId: () => string | null
  setSelectedAtomId: (id: string | null) => void
  getSelectedPath: () => string[]
  setSelectedPath: (path: string[]) => void
}

// StateAtomRegistryContext holds the active state atom registry for DevTools.
export const StateAtomRegistryContext =
  createContext<StateAtomRegistryContextValue | null>(null)

const EMPTY_ATOMS_MAP = new Map<string, StateAtomEntry>()
const EMPTY_SELECTED_PATH: string[] = []

export function useStateAtomRegistryContext() {
  return use(StateAtomRegistryContext)
}

export function useStateAtoms(): Map<string, StateAtomEntry> {
  const registry = useStateAtomRegistryContext()

  const subscribe = useCallback(
    (callback: () => void) => {
      if (!registry) return () => {}
      return registry.subscribe(callback)
    },
    [registry],
  )

  const getSnapshot = useCallback(() => {
    if (!registry) return EMPTY_ATOMS_MAP
    return registry.getAtoms()
  }, [registry])

  return useSyncExternalStore(subscribe, getSnapshot, getSnapshot)
}

export function useSelectedStateAtomId(): string | null {
  const registry = useStateAtomRegistryContext()

  const subscribe = useCallback(
    (callback: () => void) => {
      if (!registry) return () => {}
      return registry.subscribeSelectedAtom(callback)
    },
    [registry],
  )

  const getSnapshot = useCallback(() => {
    if (!registry) return null
    return registry.getSelectedAtomId()
  }, [registry])

  return useSyncExternalStore(subscribe, getSnapshot, getSnapshot)
}

export function useSelectedStatePath(): string[] {
  const registry = useStateAtomRegistryContext()

  const subscribe = useCallback(
    (callback: () => void) => {
      if (!registry) return () => {}
      return registry.subscribeSelectedAtom(callback)
    },
    [registry],
  )

  const getSnapshot = useCallback(() => {
    if (!registry) return EMPTY_SELECTED_PATH
    return registry.getSelectedPath()
  }, [registry])

  return useSyncExternalStore(subscribe, getSnapshot, getSnapshot)
}
