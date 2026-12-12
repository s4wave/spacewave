/**
 * FacadeEntry tracks one session-free shared-package facade module in this
 * browser document so a graph resync or compiler session replacement can
 * rebind all of its live ES module exports without changing the import map.
 */
export interface FacadeEntry {
  readonly servedPath: string
  readonly exportNames: readonly string[]
  readonly rebind: (next: Record<string, unknown>) => void
}

declare global {
  var __bldrFacades: Map<string, FacadeEntry> | undefined
}

function getFacadeMap(): Map<string, FacadeEntry> {
  return (globalThis.__bldrFacades ??= new Map())
}

/**
 * registerFacade records a session-free facade's live-binding setter and
 * declared export names.
 */
export function registerFacade(
  servedPath: string,
  exportNames: readonly string[],
  rebind: (next: Record<string, unknown>) => void,
): void {
  getFacadeMap().set(servedPath, { servedPath, exportNames, rebind })
}

/** listRegisteredFacades returns every shared-package facade loaded in this document. */
export function listRegisteredFacades(): readonly FacadeEntry[] {
  return [...getFacadeMap().values()]
}

/** hasRegisteredFacade reports whether servedPath is backed by a live-rebindable facade. */
export function hasRegisteredFacade(servedPath: string): boolean {
  return getFacadeMap().has(servedPath)
}

/**
 * rebindFacade validates that every named export bound by the facade still
 * exists on next, then updates the facade's live ESM bindings in place.
 * Returns the first missing export name when a prebuilt importer can no longer
 * be satisfied without reloading the document.
 */
export function rebindFacade(
  servedPath: string,
  next: Record<string, unknown>,
): { ok: true } | { ok: false; missingExport: string } {
  const entry = getFacadeMap().get(servedPath)
  if (!entry) return { ok: true }
  for (const name of entry.exportNames) {
    if (name === 'default') continue
    if (!(name in next)) {
      return { ok: false, missingExport: name }
    }
  }
  entry.rebind(next)
  return { ok: true }
}

/** resetFacadeRegistryForTest clears registered facades between unit tests. */
export function resetFacadeRegistryForTest(): void {
  globalThis.__bldrFacades?.clear()
}
