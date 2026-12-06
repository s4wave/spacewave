// WarmBoot implements the WarmBoot.tla state machine and PinnedBootSnapshot
// codec for parallel warm-cache browser boot.
//
// Invariant (NoMixedRoots): live runtime streams never attach when Track A's
// optimistically mounted UI roots differ from Track B's selected runtime roots.

export const PINNED_BOOT_SNAPSHOT_SCHEMA_VERSION = 1

// WarmBootWebViewShell records the startup-critical root WebView's pinned
// script and stylesheet URLs so Track A can preload them in parallel with
// Track B on a warm reload.
export interface WarmBootWebViewShell {
  scriptPath?: string
  htmlLinks?: string[]
}

// PinnedBootSnapshot captures the generation-scoped plugin manifest roots and
// pinned import map from the last verified boot.
export interface PinnedBootSnapshot {
  schemaVersion: number
  generationId: string
  pluginRoots: Record<string, string>
  pinnedImportMap: Record<string, string>
  webViewShell?: WarmBootWebViewShell
}

export type WarmBootPhase =
  | 'ColdBoot'
  | 'WarmOptimisticShell'
  | 'ReconcilingRoots'
  | 'WarmAttached'
  | 'GenerationMismatch'

export type WarmBootReconcileResult =
  | { outcome: 'matched' }
  | { outcome: 'mismatch'; nextSnapshot: PinnedBootSnapshot }

// buildPinnedBootSnapshotCachePath returns the generation-scoped Cache API path
// used to persist a release generation's PinnedBootSnapshot.
export function buildPinnedBootSnapshotCachePath(generationId: string): string {
  return `/__bldr_pinned_boot_snapshot__/${encodeURIComponent(generationId)}.json`
}

// isValidPinnedBootSnapshot checks structural validity of a decoded snapshot.
export function isValidPinnedBootSnapshot(
  value: unknown,
): value is PinnedBootSnapshot {
  if (!value || typeof value !== 'object') {
    return false
  }
  const obj = value as Partial<PinnedBootSnapshot>
  if (
    obj.schemaVersion !== PINNED_BOOT_SNAPSHOT_SCHEMA_VERSION ||
    typeof obj.generationId !== 'string' ||
    obj.generationId.length === 0 ||
    !obj.pluginRoots ||
    typeof obj.pluginRoots !== 'object' ||
    !obj.pinnedImportMap ||
    typeof obj.pinnedImportMap !== 'object'
  ) {
    return false
  }
  return Object.keys(obj.pluginRoots).length > 0
}

// pluginRootsMatch reports whether every pinned plugin root in expected matches
// the root selected by the booting runtime.
export function pluginRootsMatch(
  expected: Readonly<Record<string, string>>,
  actual: Readonly<Record<string, string>>,
): boolean {
  const entries = Object.entries(expected)
  if (entries.length === 0) {
    return false
  }
  for (const [pluginId, expectedRoot] of entries) {
    if (!expectedRoot || actual[pluginId] !== expectedRoot) {
      return false
    }
  }
  return true
}

// WarmBootMachine tracks the warm-boot reconciliation lifecycle matching
// WarmBoot.tla.
export class WarmBootMachine {
  private _phase: WarmBootPhase = 'ColdBoot'
  private _generationId?: string
  private _uiRoots: Record<string, string> | null = null
  private _streamsAttached = false
  private _pinnedImportMap: Record<string, string> = {}
  private _webViewShell?: WarmBootWebViewShell

  public get phase(): WarmBootPhase {
    return this._phase
  }

  public get generationId(): string | undefined {
    return this._generationId
  }

  public get uiRoots(): Readonly<Record<string, string>> | null {
    return this._uiRoots
  }

  public get webViewShell(): WarmBootWebViewShell | undefined {
    return this._webViewShell
  }

  public get streamsAttached(): boolean {
    return this._streamsAttached
  }

  // buildSnapshot constructs a schema-valid PinnedBootSnapshot owned by this
  // module so callers never duplicate snapshot schema fields.
  public buildSnapshot(
    pluginRoots: Readonly<Record<string, string>>,
    webViewShell?: WarmBootWebViewShell,
  ): PinnedBootSnapshot | null {
    if (Object.keys(pluginRoots).length === 0) {
      return null
    }
    const hasShell =
      Boolean(webViewShell?.scriptPath) ||
      (webViewShell?.htmlLinks?.length ?? 0) > 0
    return {
      schemaVersion: PINNED_BOOT_SNAPSHOT_SCHEMA_VERSION,
      generationId: this._generationId ?? '',
      pluginRoots: { ...pluginRoots },
      pinnedImportMap: { ...this._pinnedImportMap },
      ...(hasShell ? { webViewShell: { ...webViewShell } } : {}),
    }
  }

  // navigate begins a boot against the promoted generation and any persisted
  // PinnedBootSnapshot. Enters WarmOptimisticShell only when the snapshot
  // belongs to the promoted generation and holds non-empty roots.
  public navigate(
    promotedGenerationId: string | undefined,
    snapshot: PinnedBootSnapshot | null,
  ): WarmBootPhase {
    this._streamsAttached = false
    if (
      promotedGenerationId &&
      snapshot &&
      isValidPinnedBootSnapshot(snapshot) &&
      snapshot.generationId === promotedGenerationId
    ) {
      this._generationId = promotedGenerationId
      this._uiRoots = { ...snapshot.pluginRoots }
      this._pinnedImportMap = { ...snapshot.pinnedImportMap }
      this._webViewShell = snapshot.webViewShell
        ? {
            scriptPath: snapshot.webViewShell.scriptPath,
            htmlLinks: snapshot.webViewShell.htmlLinks
              ? [...snapshot.webViewShell.htmlLinks]
              : undefined,
          }
        : undefined
      this._phase = 'WarmOptimisticShell'
      return this._phase
    }
    this._generationId = promotedGenerationId
    this._uiRoots = null
    this._pinnedImportMap = {}
    this._webViewShell = undefined
    this._phase = 'ColdBoot'
    return this._phase
  }

  // startReconciling transitions WarmOptimisticShell -> ReconcilingRoots once
  // Track B's GoScript runtime has opened storage and selected roots.
  public startReconciling(): void {
    if (this._phase !== 'WarmOptimisticShell') {
      throw new Error(
        `WarmBootMachine: cannot start reconciling from phase ${this._phase}`,
      )
    }
    this._phase = 'ReconcilingRoots'
  }

  // reconcile compares Track B's selected roots against Track A's mounted UI
  // roots. On match it attaches streams (WarmAttached). On mismatch it keeps
  // streams detached (GenerationMismatch) and returns the updated snapshot to
  // persist before one clean reload.
  public reconcile(
    selectedPluginRoots: Readonly<Record<string, string>>,
    updatedPinnedImportMap?: Readonly<Record<string, string>>,
  ): WarmBootReconcileResult {
    if (this._phase !== 'ReconcilingRoots') {
      throw new Error(
        `WarmBootMachine: cannot reconcile from phase ${this._phase}`,
      )
    }
    if (this._uiRoots && pluginRootsMatch(this._uiRoots, selectedPluginRoots)) {
      this._streamsAttached = true
      this._phase = 'WarmAttached'
      return { outcome: 'matched' }
    }
    this._streamsAttached = false
    this._phase = 'GenerationMismatch'
    const nextSnapshot: PinnedBootSnapshot = {
      schemaVersion: PINNED_BOOT_SNAPSHOT_SCHEMA_VERSION,
      generationId: this._generationId ?? '',
      pluginRoots: { ...selectedPluginRoots },
      pinnedImportMap: updatedPinnedImportMap
        ? { ...updatedPinnedImportMap }
        : { ...this._pinnedImportMap },
    }
    return { outcome: 'mismatch', nextSnapshot }
  }

  // completeColdBoot finishes a runtime-first ColdBoot and returns the
  // PinnedBootSnapshot to persist for the next warm navigation.
  public completeColdBoot(
    generationId: string,
    pluginRoots: Readonly<Record<string, string>>,
    pinnedImportMap: Readonly<Record<string, string>>,
  ): PinnedBootSnapshot {
    if (this._phase !== 'ColdBoot') {
      throw new Error(
        `WarmBootMachine: cannot complete cold boot from phase ${this._phase}`,
      )
    }
    this._generationId = generationId
    this._uiRoots = { ...pluginRoots }
    this._pinnedImportMap = { ...pinnedImportMap }
    this._streamsAttached = true
    this._phase = 'WarmAttached'
    return {
      schemaVersion: PINNED_BOOT_SNAPSHOT_SCHEMA_VERSION,
      generationId,
      pluginRoots: { ...pluginRoots },
      pinnedImportMap: { ...pinnedImportMap },
    }
  }
}
