import type { AppSource } from '../../sdk/sync/app.js'
import { publicError, type SyncError } from '../../sdk/sync/errors.js'
import type { QueryDefinition } from '../../sdk/sync/query.js'
import type { Schema, Validator } from '../../sdk/sync/schema.js'

/** ReadEntrySnapshot is the immutable snapshot observed by useSyncExternalStore. */
export type ReadEntrySnapshot =
  | { readonly status: 'pending'; readonly promise: Promise<void> }
  | { readonly status: 'current'; readonly value: unknown }
  | { readonly status: 'error'; readonly error: SyncError }

interface ReadEntry {
  readonly key: string
  readonly controller: AbortController
  readonly committedRefs: Set<symbol>
  readonly pendingRefs: Set<symbol>
  readonly listeners: Set<() => void>
  snapshot: ReadEntrySnapshot
  resolveInitial: () => void
  settled: boolean
}

/**
 * ReadStore owns one live watch stream per distinct query key for one open pane.
 * Streams start on first read (including suspended renders), share across hooks
 * with identical keys, and close deterministically when no committed or active
 * speculative render references them, with no timer.
 */
export class ReadStore {
  private readonly entries = new Map<string, ReadEntry>()
  private readonly slotPendingKey = new Map<symbol, string>()
  private readonly refreshingSlots = new Set<symbol>()
  private readonly refreshingListeners = new Set<() => void>()
  private disposed = false

  constructor(private readonly source: AppSource<Schema>) {}

  /** read returns the current snapshot for key, starting its watch stream if needed. */
  read(
    slot: symbol,
    key: string,
    definition: QueryDefinition<Schema, Validator, unknown>,
    args: unknown,
  ): ReadEntrySnapshot {
    // Release any previous speculative read owned by this hook slot.
    const previousKey = this.slotPendingKey.get(slot)
    if (previousKey !== undefined && previousKey !== key) {
      this.releasePending(slot, previousKey)
    }

    // Reuse an existing stream for this key or start a new one.
    let entry = this.entries.get(key)
    if (!entry) {
      entry = this.startEntry(key, definition, args)
      this.entries.set(key, entry)
    }

    // Track this slot as a speculative reader until its commit subscribes.
    if (!entry.committedRefs.has(slot)) {
      entry.pendingRefs.add(slot)
      this.slotPendingKey.set(slot, key)
    } else if (previousKey === key) {
      this.slotPendingKey.delete(slot)
    }
    return entry.snapshot
  }

  /** getSnapshot returns the latest snapshot for key for useSyncExternalStore. */
  getSnapshot(key: string): ReadEntrySnapshot | undefined {
    return this.entries.get(key)?.snapshot
  }

  /** subscribe commits slot to key and closes the stream when the last reader unsubscribes. */
  subscribe(slot: symbol, key: string, listener: () => void): () => void {
    // Look up the active stream entry for key.
    const entry = this.entries.get(key)
    if (!entry) return () => {}

    // Promote slot from speculative pending to committed.
    entry.pendingRefs.delete(slot)
    if (this.slotPendingKey.get(slot) === key) {
      this.slotPendingKey.delete(slot)
    }
    entry.committedRefs.add(slot)
    entry.listeners.add(listener)

    return () => {
      entry.listeners.delete(listener)
      entry.committedRefs.delete(slot)
      this.maybeCloseEntry(entry)
    }
  }

  /** pruneUncommitted closes any stream whose render was abandoned before committing. */
  pruneUncommitted(): void {
    for (const entry of this.entries.values()) {
      if (entry.committedRefs.size === 0) {
        this.closeEntry(entry)
      }
    }
  }

  /** setSlotRefreshing updates whether a hook slot is currently showing previous rows. */
  setSlotRefreshing(slot: symbol, refreshing: boolean): void {
    const had = this.refreshingSlots.has(slot)
    if (refreshing === had) return
    if (refreshing) {
      this.refreshingSlots.add(slot)
    } else {
      this.refreshingSlots.delete(slot)
    }
    for (const listener of this.refreshingListeners) {
      listener()
    }
  }

  /** isRefreshing reports whether any query hook in this pane is catching up. */
  isRefreshing(): boolean {
    return this.refreshingSlots.size > 0
  }

  /** subscribeRefreshing notifies listeners when the pane's catching-up flag changes. */
  subscribeRefreshing(listener: () => void): () => void {
    this.refreshingListeners.add(listener)
    return () => {
      this.refreshingListeners.delete(listener)
    }
  }

  /** activeStreamCount returns the number of currently open watch streams. */
  activeStreamCount(): number {
    return this.entries.size
  }

  /** dispose closes every open watch stream when the pane unmounts or resets. */
  dispose(): void {
    this.disposed = true
    for (const entry of this.entries.values()) {
      this.closeEntry(entry)
    }
    this.slotPendingKey.clear()
    this.refreshingSlots.clear()
  }

  // releasePending removes slot's speculative claim and closes the stream if unused.
  private releasePending(slot: symbol, key: string): void {
    // Drop this slot's pending claim and close the entry if no reader remains.
    if (this.slotPendingKey.get(slot) === key) {
      this.slotPendingKey.delete(slot)
    }
    const entry = this.entries.get(key)
    if (!entry) return
    entry.pendingRefs.delete(slot)
    this.maybeCloseEntry(entry)
  }

  // maybeCloseEntry closes an entry once no committed or speculative reader holds it.
  private maybeCloseEntry(entry: ReadEntry): void {
    if (entry.committedRefs.size === 0 && entry.pendingRefs.size === 0) {
      this.closeEntry(entry)
    }
  }

  // closeEntry aborts the entry's watch stream and removes it from the store.
  private closeEntry(entry: ReadEntry): void {
    // Detach the entry from store maps, abort its stream, and settle any waiter.
    if (this.entries.get(entry.key) === entry) {
      this.entries.delete(entry.key)
    }
    for (const slot of entry.pendingRefs) {
      if (this.slotPendingKey.get(slot) === entry.key) {
        this.slotPendingKey.delete(slot)
      }
    }
    entry.pendingRefs.clear()
    entry.committedRefs.clear()
    entry.listeners.clear()
    entry.controller.abort()
    if (!entry.settled) {
      entry.settled = true
      entry.resolveInitial()
    }
  }

  // startEntry opens one live watch stream and feeds updates into subscribers.
  private startEntry(
    key: string,
    definition: QueryDefinition<Schema, Validator, unknown>,
    args: unknown,
  ): ReadEntry {
    // Allocate the abort controller and initial suspense promise for this stream.
    const controller = new AbortController()
    let resolveInitial!: () => void
    const promise = new Promise<void>((resolve) => {
      resolveInitial = resolve
    })
    const entry: ReadEntry = {
      key,
      controller,
      committedRefs: new Set(),
      pendingRefs: new Set(),
      listeners: new Set(),
      snapshot: { status: 'pending', promise },
      resolveInitial,
      settled: false,
    }

    // Consume the live watch stream until aborted or terminated by error.
    void (async () => {
      try {
        for await (const update of this.source.watch(
          definition,
          args,
          controller.signal,
        )) {
          if (controller.signal.aborted || this.disposed) return
          if (update.status === 'current') {
            entry.snapshot = { status: 'current', value: update.value }
          } else {
            entry.snapshot = { status: 'error', error: update.error }
          }
          if (!entry.settled) {
            entry.settled = true
            entry.resolveInitial()
          }
          for (const listener of entry.listeners) {
            listener()
          }
        }
      } catch (error) {
        if (controller.signal.aborted || this.disposed) return
        entry.snapshot = { status: 'error', error: publicError(error) }
        if (!entry.settled) {
          entry.settled = true
          entry.resolveInitial()
        }
        for (const listener of entry.listeners) {
          listener()
        }
      }
    })()

    return entry
  }
}
