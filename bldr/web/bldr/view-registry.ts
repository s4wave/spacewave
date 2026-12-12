/** viewHandleSymbol identifies a live view handle across canonical @aptre/bldr imports. */
const viewHandleSymbol = Symbol.for('bldr.viewHandle')

/** ViewHandle exposes the latest module namespace for one live frontend entrypoint. */
export interface ViewHandle<T = Record<string, unknown>> {
  readonly [viewHandleSymbol]: true
  readonly entrypoint: string
  readonly generation: number
  getNamespace(): T
  subscribe(listener: () => void): () => void
}

/** MutableViewHandle is the document registry's internal mutable handle record. */
interface MutableViewHandle<T = Record<string, unknown>> extends ViewHandle<T> {
  generation: number
  publish(next: T): void
}

declare global {
  var __bldrViewRegistry: Map<string, MutableViewHandle> | undefined
  var __bldrShimRegistry: Map<string, Record<string, unknown>> | undefined
  var __bldrLastChangedShim: string | undefined
}

/** isViewHandle reports whether value is a live ViewHandle published by a view wrapper. */
export function isViewHandle<T = Record<string, unknown>>(
  value: unknown,
): value is ViewHandle<T> {
  return (
    value !== null &&
    typeof value === 'object' &&
    viewHandleSymbol in value &&
    (value as Record<symbol, unknown>)[viewHandleSymbol] === true
  )
}

/** getViewRegistry returns the document-owned map of live view handles. */
function getViewRegistry(): Map<string, MutableViewHandle> {
  return (globalThis.__bldrViewRegistry ??= new Map())
}

/**
 * publishView records the latest namespace for entrypoint in the document
 * registry and notifies subscribers whenever a new module instance arrives.
 */
export function publishView<T extends Record<string, unknown>>(
  entrypoint: string,
  namespace: T,
): ViewHandle<T> {
  // Reuse the existing handle so mounted views receive updates on replacement.
  const registry = getViewRegistry()
  const existing = registry.get(entrypoint) as MutableViewHandle<T> | undefined
  if (existing) {
    existing.publish(namespace)
    return existing
  }

  // Allocate a new handle for this entrypoint's first publication.
  let current = namespace
  let generation = 1
  const listeners = new Set<() => void>()
  const handle: MutableViewHandle<T> = {
    [viewHandleSymbol]: true,
    entrypoint,
    get generation() {
      return generation
    },
    set generation(value: number) {
      generation = value
    },
    getNamespace() {
      return current
    },
    subscribe(listener: () => void) {
      listeners.add(listener)
      return () => {
        listeners.delete(listener)
      }
    },
    publish(next: T) {
      if (next === current) return
      current = next
      generation += 1
      for (const listener of listeners) {
        listener()
      }
    },
  }
  registry.set(entrypoint, handle as MutableViewHandle)
  return handle
}

/** listPublishedViews returns the entrypoint paths registered in this document. */
export function listPublishedViews(): string[] {
  return [...getViewRegistry().keys()]
}

/** getShimRegistry returns the document-owned map of loaded shared-package shims. */
function getShimRegistry(): Map<string, Record<string, unknown>> {
  return (globalThis.__bldrShimRegistry ??= new Map())
}

/**
 * publishShim records the source namespace for a shared-package shim and
 * reports whether a previously loaded shim switched to a new module instance.
 */
export function publishShim(
  servedPath: string,
  namespace: Record<string, unknown>,
): boolean {
  const registry = getShimRegistry()
  const previous = registry.get(servedPath)
  registry.set(servedPath, namespace)
  if (previous !== undefined && previous !== namespace) {
    globalThis.__bldrLastChangedShim = servedPath
    return true
  }
  return false
}

/** listPublishedShims returns the served paths of shared-package shims loaded in this document. */
export function listPublishedShims(): string[] {
  return [...getShimRegistry().keys()]
}

/** consumeLastChangedShim returns and clears the last shim whose instance changed. */
export function consumeLastChangedShim(): string | undefined {
  const changed = globalThis.__bldrLastChangedShim
  globalThis.__bldrLastChangedShim = undefined
  return changed
}
