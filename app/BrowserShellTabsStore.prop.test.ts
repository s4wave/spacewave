import * as fc from 'fast-check'
import type { AsyncCommand } from 'fast-check'
import { afterEach, describe, expect, it } from 'vitest'

import {
  OutcomeTracker,
  runAsyncModelProperty,
  sameCanonical,
} from '@s4wave/web/test/state-machine.js'

import {
  BROWSER_SHELL_TABS_STORAGE_KEY,
  BrowserShellTabsStore,
  BrowserShellTabsStoreError,
  type BrowserShellTabRecord,
  type BrowserShellTabsSnapshot,
} from './BrowserShellTabsStore.js'
import { DEFAULT_HOME_TAB, getTabNameFromPath } from './shell-tab.js'

// Drives random event sequences via fast-check against two Shell Tab stores
// that share one localStorage, as two browser tabs do, and checks each step
// against a reference model with automatic shrinking and seed replay.

const IDS = ['t0', 't1', 't2', 't3', 't4'] as const
const PATHS = ['/', '/community', '/docs/a', '/u/1/settings/x', '/zz'] as const
const NOW = 1000

type TabEvent =
  | {
      kind: 'create'
      writer: number
      versioned: boolean
      id: string
      path: string
      name?: string
      customName?: string
    }
  | {
      kind: 'updatePath'
      writer: number
      versioned: boolean
      id: string
      path: string
    }
  | {
      kind: 'updateName'
      writer: number
      versioned: boolean
      id: string
      name: string
    }
  | {
      kind: 'rename'
      writer: number
      versioned: boolean
      id: string
      customName?: string
    }
  | { kind: 'close'; writer: number; versioned: boolean; id: string }
  | {
      kind: 'reset'
      writer: number
      versioned: boolean
      id?: string
      path?: string
      customName?: string
    }

interface TabModel {
  epoch: number
  revision: number
  records: BrowserShellTabRecord[]
}

interface TabReal {
  stores: BrowserShellTabsStore[]
}

class SerialLocks {
  private tail = Promise.resolve()

  request<T>(
    _name: string,
    _options: LockOptions,
    callback: (lock: Lock) => T | PromiseLike<T>,
  ): Promise<Awaited<T>> {
    const run = this.tail.then(() => callback({} as Lock))
    this.tail = run.then(
      () => undefined,
      () => undefined,
    )
    return run as Promise<Awaited<T>>
  }
}

// applyModel returns the error code the store must raise, or applies the event
// to the model. '*fresh*' marks a replacement record ID the model adopts from
// the store's published snapshot.
function applyModel(
  model: TabModel,
  event: TabEvent,
  stale: boolean,
): string | null {
  if (stale) return 'stale-version'
  const find = (id: string) => model.records.findIndex((r) => r.id === id)
  switch (event.kind) {
    case 'create': {
      if (find(event.id) >= 0) return 'id-collision'
      const seq = Math.max(0, ...model.records.map((r) => r.creationSequence))
      model.records = [
        ...model.records,
        {
          id: event.id,
          path: event.path,
          name: event.name || getTabNameFromPath(event.path),
          customName: event.customName || undefined,
          creationSequence: seq + 1,
        },
      ]
      model.revision += 1
      return null
    }
    case 'updatePath':
    case 'updateName':
    case 'rename': {
      const i = find(event.id)
      if (i < 0) return 'record-not-found'
      const r = { ...model.records[i] }
      if (event.kind === 'updatePath') {
        r.path = event.path
        r.name = getTabNameFromPath(event.path)
      } else if (event.kind === 'updateName') {
        r.name = event.name || getTabNameFromPath(r.path)
      } else {
        r.customName = event.customName || undefined
      }
      model.records = model.records.map((c, j) => (j === i ? r : c))
      model.revision += 1
      return null
    }
    case 'close': {
      const i = find(event.id)
      if (i < 0) return 'record-not-found'
      model.records =
        model.records.length === 1
          ? [
              {
                id: '*fresh*',
                path: DEFAULT_HOME_TAB.path,
                name: DEFAULT_HOME_TAB.name,
                creationSequence: 1,
              },
            ]
          : model.records.filter((_, j) => j !== i)
      model.revision += 1
      return null
    }
    case 'reset': {
      const path = event.path ?? DEFAULT_HOME_TAB.path
      model.records = [
        {
          id: event.id ?? `${DEFAULT_HOME_TAB.id}-${NOW}`,
          path,
          name: getTabNameFromPath(path),
          customName: event.customName || undefined,
          creationSequence: 1,
        },
      ]
      model.epoch += 1
      model.revision = 1
      return null
    }
  }
}

function dispatchEvent(
  store: BrowserShellTabsStore,
  event: TabEvent,
): Promise<unknown> {
  const snap = store.getSnapshot()
  const version = event.versioned
    ? { epoch: snap.epoch, revision: snap.revision }
    : undefined
  switch (event.kind) {
    case 'create':
      return store.create(
        {
          id: event.id,
          path: event.path,
          name: event.name,
          customName: event.customName,
        },
        version,
      )
    case 'updatePath':
      return store.updatePath(event.id, event.path, version)
    case 'updateName':
      return store.updateName(event.id, event.name, version)
    case 'rename':
      return store.rename(event.id, event.customName, version)
    case 'close':
      return store.close(event.id, version)
    case 'reset':
      return store.reset(
        { id: event.id, path: event.path, customName: event.customName },
        version,
      )
  }
}

class TabEventCommand implements AsyncCommand<TabModel, TabReal> {
  constructor(
    private readonly event: TabEvent,
    private readonly tracker: OutcomeTracker,
  ) {}

  check(): boolean {
    return true
  }

  async run(model: TabModel, real: TabReal): Promise<void> {
    const writer = real.stores[this.event.writer]
    const seen = writer.getSnapshot()
    const before = localStorage.getItem(BROWSER_SHELL_TABS_STORAGE_KEY)
    const stale =
      this.event.versioned &&
      (seen.epoch !== model.epoch || seen.revision !== model.revision)
    const want = applyModel(model, this.event, stale)

    let got: string | null = null
    try {
      await dispatchEvent(writer, this.event)
    } catch (error) {
      got =
        error instanceof BrowserShellTabsStoreError
          ? error.code
          : `unexpected ${String(error)}`
    }

    const outcome =
      this.event.kind === 'close' &&
      want === null &&
      model.records[0]?.id === '*fresh*'
        ? 'close-last'
        : `${this.event.kind}:${want ?? 'ok'}`
    this.tracker.record(outcome)

    if (got !== want) {
      throw new Error(`${this.toString()}: error ${got}, model expects ${want}`)
    }
    if (want !== null) {
      if (localStorage.getItem(BROWSER_SHELL_TABS_STORAGE_KEY) !== before) {
        throw new Error(`${this.toString()}: rejected mutation changed storage`)
      }
      return
    }

    const raw = localStorage.getItem(BROWSER_SHELL_TABS_STORAGE_KEY)
    if (!raw) throw new Error(`${this.toString()}: nothing stored`)
    const stored = JSON.parse(raw) as Record<string, unknown>
    const published = writer.getSnapshot()
    if (!sameCanonical(stored, published)) {
      throw new Error(
        `${this.toString()}: stored keys ${Object.keys(stored).join(',')} differ from published ${Object.keys(published).join(',')}`,
      )
    }

    const fresh = model.records.find((r) => r.id === '*fresh*')
    if (fresh) fresh.id = published.records[0]?.id ?? fresh.id

    const views: [string, BrowserShellTabsSnapshot][] = [
      ['writer', published],
      ['observer', real.stores[2].read()],
    ]
    for (const [label, snap] of views) {
      if (snap.epoch !== model.epoch || snap.revision !== model.revision) {
        throw new Error(
          `${this.toString()}: ${label} at ${snap.epoch}/${snap.revision}, model at ${model.epoch}/${model.revision}`,
        )
      }
      if (!sameCanonical(snap.records, model.records)) {
        throw new Error(
          `${this.toString()}: ${label} records ${JSON.stringify(snap.records)} differ from model ${JSON.stringify(model.records)}`,
        )
      }
      if (snap.records.length === 0) {
        throw new Error(`${this.toString()}: ${label} has no tab`)
      }
      const ids = new Set(snap.records.map((r) => r.id))
      const seqs = new Set(snap.records.map((r) => r.creationSequence))
      if (ids.size !== snap.records.length) {
        throw new Error(`${this.toString()}: duplicate id`)
      }
      if (seqs.size !== snap.records.length) {
        throw new Error(`${this.toString()}: duplicate creationSequence`)
      }
    }
  }

  toString(): string {
    return JSON.stringify(this.event)
  }
}

function buildCommands(
  tracker: OutcomeTracker,
): fc.Arbitrary<AsyncCommand<TabModel, TabReal>>[] {
  const writer = fc.constantFrom(0, 1)
  const versioned = fc.boolean()
  const id = fc.constantFrom(...IDS)
  const path = fc.constantFrom(...PATHS)
  return [
    fc
      .record({
        kind: fc.constant('create' as const),
        writer,
        versioned,
        id,
        path,
        name: fc.constantFrom(undefined, '', 'Named'),
        customName: fc.constantFrom(undefined, '', 'Custom'),
      })
      .map((e) => new TabEventCommand(e, tracker)),
    fc
      .record({
        kind: fc.constant('updatePath' as const),
        writer,
        versioned,
        id,
        path,
      })
      .map((e) => new TabEventCommand(e, tracker)),
    fc
      .record({
        kind: fc.constant('updateName' as const),
        writer,
        versioned,
        id,
        name: fc.constantFrom('', 'Title'),
      })
      .map((e) => new TabEventCommand(e, tracker)),
    fc
      .record({
        kind: fc.constant('rename' as const),
        writer,
        versioned,
        id,
        customName: fc.constantFrom(undefined, '', 'Renamed'),
      })
      .map((e) => new TabEventCommand(e, tracker)),
    fc
      .record({
        kind: fc.constant('close' as const),
        writer,
        versioned,
        id,
      })
      .map((e) => new TabEventCommand(e, tracker)),
    fc
      .record({
        kind: fc.constant('reset' as const),
        writer,
        versioned,
        id: fc.constantFrom(undefined, ...IDS),
        path: fc.constantFrom(undefined, ...PATHS),
        customName: fc.constantFrom(undefined, '', 'Custom'),
      })
      .map((e) => new TabEventCommand(e, tracker)),
  ]
}

describe('BrowserShellTabsStore properties', () => {
  afterEach(() => {
    localStorage.clear()
  })

  // The stored JSON must equal the published snapshot, so other tabs receive
  // the snapshot and nothing beside it.
  it('agrees with the model and stores what it publishes', async () => {
    const tracker = new OutcomeTracker()
    await runAsyncModelProperty<TabModel, TabReal>({
      commands: buildCommands(tracker),
      options: { numRuns: 200, maxCommands: 40 },
      setup: () => {
        localStorage.clear()
        // stores[0] and stores[1] write; stores[2] only observes so versioned
        // writes can go stale across tabs.
        const stores = [0, 1, 2].map(
          () =>
            new BrowserShellTabsStore({
              locks: new SerialLocks() as unknown as Pick<
                LockManager,
                'request'
              >,
              storageEvents: false,
              now: () => NOW,
            }),
        )
        return {
          model: { epoch: 0, revision: 0, records: [] },
          real: { stores },
        }
      },
    })
    expect(tracker.count('create:ok')).toBeGreaterThan(0)
    expect(tracker.count('close-last')).toBeGreaterThan(0)
  }, 120_000)
})
