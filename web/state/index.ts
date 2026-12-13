// index is a public @s4wave/web module path. Plugins built against
// earlier releases import these names from it at runtime, so it keeps
// re-exporting them; scripts/check-web-export-surface.ts guards the surface.

export { StateDebugger, StateNamespaceProvider } from './persist.js'
export type {
  Atom,
  DerivedAtom,
  StateAtomAccessor,
  StateAtomValue,
  StateNamespace,
  StateType,
  Storage,
} from './persist-store.js'
export {
  LocalStorageImpl,
  StateNamespaceContext,
  StorageAtom,
  atom,
  atomWithLocalStorage,
  useMemoPath,
  useParentStateNamespace,
  useStateAtom,
  useStateAtomValue,
  useStateNamespace,
  useStateReducerAtom,
} from './persist-store.js'
export {
  clearInteracted,
  hasInteracted,
  markInteracted,
} from './interaction.js'
export {
  useBackendStateAtom,
  useBackendStateAtomValue,
} from './useBackendStateAtom.js'
export { useStateAtomResource } from './useStateAtomResource.js'
