import { use, useMemo, useSyncExternalStore, type ReactNode } from 'react'

import {
  StateNamespaceContext,
  atom,
  useMemoPath,
  type Atom,
  type StateAtomAccessor,
  type StateNamespace,
  type StateType,
} from './persist-store.js'

export type {
  Atom,
  DerivedAtom,
  StateAtomAccessor,
  StateAtomValue,
  StateNamespace,
  StateType,
  Storage,
} from './persist-store.js'

/**
 * StateNamespaceProvider is a provider component for managing namespaced state.
 */
export function StateNamespaceProvider({
  children,
  namespace: namespaceProp,
  rootAtom,
  stateNamespace,
  stateAtomAccessor,
  inheritStateAtomAccessor = true,
}: {
  children?: ReactNode
  namespace?: string[]
  rootAtom?: Atom<StateType>
  stateNamespace?: StateNamespace
  stateAtomAccessor?: StateAtomAccessor
  inheritStateAtomAccessor?: boolean
}) {
  const parentContext = use(StateNamespaceContext)
  const inheritedNamespace = stateNamespace?.namespace
  const namespace = useMemoPath(inheritedNamespace ?? namespaceProp)
  const contextValue = useMemo(() => {
    const parentNamespace = parentContext?.namespace ?? []
    const childNamespace = inheritedNamespace
      ? namespace
      : namespace.length > 0
        ? [...parentNamespace, ...namespace]
        : parentNamespace

    return {
      namespace: childNamespace,
      stateAtom: rootAtom ?? parentContext?.stateAtom ?? atom<StateType>({}),
      stateAtomAccessor:
        stateAtomAccessor ??
        (inheritStateAtomAccessor
          ? parentContext?.stateAtomAccessor
          : undefined),
    }
  }, [
    inheritedNamespace,
    rootAtom,
    namespace,
    parentContext?.namespace,
    parentContext?.stateAtom,
    parentContext?.stateAtomAccessor,
    stateAtomAccessor,
    inheritStateAtomAccessor,
  ])

  return (
    <StateNamespaceContext.Provider value={contextValue}>
      {children}
    </StateNamespaceContext.Provider>
  )
}

/**
 * StateDebugger is a component for debugging namespace state.
 * Displays the current state for the active namespace.
 */
export function StateDebugger() {
  const { namespace = [], stateAtom = null } = use(StateNamespaceContext) ?? {}
  const state = useSyncExternalStore(
    (callback) => stateAtom?.subscribe(callback) ?? (() => {}),
    () => stateAtom?.get() ?? {},
    () => stateAtom?.get() ?? {},
  )

  const getCurrentState = useMemo(() => {
    if (!stateAtom) return {}
    let current = state
    for (const segment of namespace) {
      current = (current[segment] as StateType) || {}
    }
    return current
  }, [state, namespace, stateAtom])

  const currentState = getCurrentState
  return <pre>{JSON.stringify(currentState, null, 2)}</pre>
}
