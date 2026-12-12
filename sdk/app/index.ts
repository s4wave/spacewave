import { z } from 'zod'

import { defineApp as defineSyncApp, type AppDefinition } from '../sync/app.js'
import { SyncError } from '../sync/errors.js'
import {
  defineQuery,
  type QueryContext,
  type QueryDefinition,
} from '../sync/query.js'
import type {
  MutationContext,
  Principal,
  Schema,
  TransactionCollection,
  Validator,
} from '../sync/schema.js'

export { z }

/** V is the Zod validator base accepted by Space app declarations. */
export type V = z.ZodType

/** Out extracts the validated output type of a collection or input schema. */
export type Out<T extends V> = z.output<T>

/** In extracts the accepted input type of a collection or input schema. */
export type In<T extends V> = z.input<T>

/** Collections maps collection names to their record validators. */
export type Collections = Record<string, V>

/** Row is one stored record with its key. */
export interface Row<T> {
  readonly key: string
  readonly value: T
}

/** ReadTable exposes snapshot reads for one collection inside a query. */
export interface ReadTable<T extends V> {
  get(key: string): Promise<Out<T> | undefined>
  all(prefix?: string): Promise<Row<Out<T>>[]>
}

/** Table adds writes and atomic record helpers for one collection inside a mutation. */
export interface Table<T extends V> extends ReadTable<T> {
  put(key: string, value: In<T>): Promise<void>
  delete(key: string): Promise<void>
  update(key: string, fn: (value: Out<T>) => In<T>): Promise<Out<T>>
  putIfAbsent(key: string, value: In<T>): Promise<boolean>
}

type ReadDb<C extends Collections> = {
  readonly [K in keyof C]: ReadTable<C[K]>
}

type Db<C extends Collections> = { readonly [K in keyof C]: Table<C[K]> }

/** Info carries the caller identity and cancellation signal for a handler. */
export interface Info {
  readonly principal: string
  readonly signal: AbortSignal
}

type Handler<D, A, R> = (db: D, args: A, info: Info) => Promise<R> | R

/** AppOptions names the app, its display metadata, and its stored collections. */
export interface AppOptions<C extends Collections> {
  id: string
  version: number
  title: string
  description?: string
  icon?: string
  collections: C
}

/**
 * App is the typed declaration handle shared by the backend entry and the viewer.
 * M maps each mutation name to [argument, result]; Q does the same for queries.
 * Each chained call returns a new handle whose M or Q includes the added name.
 */
export interface App<
  C extends Collections,
  M extends Record<string, [unknown, unknown]> = {},
  Q extends Record<string, [unknown, unknown]> = {},
> {
  readonly id: string

  mutation<K extends string, R>(
    name: K,
    run: Handler<Db<C>, void, R>,
  ): App<C, M & Record<K, [void, Awaited<R>]>, Q>
  mutation<K extends string, I extends V, R>(
    name: K,
    input: I,
    run: Handler<Db<C>, Out<I>, R>,
  ): App<C, M & Record<K, [In<I>, Awaited<R>]>, Q>

  query<K extends string, R>(
    name: K,
    run: Handler<ReadDb<C>, void, R>,
  ): App<C, M, Q & Record<K, [void, Awaited<R>]>>
  query<K extends string, I extends V, R>(
    name: K,
    input: I,
    run: Handler<ReadDb<C>, Out<I>, R>,
  ): App<C, M, Q & Record<K, [In<I>, Awaited<R>]>>

  create(key: string, seed?: keyof M & string): App<C, M, Q>
}

/** APP_DECLARATION_FORMAT is the wire-stable format number carried by every App declaration. */
export const APP_DECLARATION_FORMAT = 1

/** APP_DECLARATION_SYMBOL tags an App handle with its runtime metadata without exposing it on the public type. */
export const APP_DECLARATION_SYMBOL = Symbol.for('spacewave.AppDeclaration')

/** MutationEntry stores the runtime input validator and handler for one declared mutation. */
export interface MutationEntry {
  readonly input: Validator
  readonly hasInput: boolean
  readonly run: (
    db: Record<string, Table<V>>,
    args: unknown,
    info: Info,
  ) => Promise<unknown> | unknown
}

/** QueryEntry stores the runtime input validator and handler for one declared query. */
export interface QueryEntry {
  readonly input: Validator
  readonly hasInput: boolean
  readonly run: (
    db: Record<string, ReadTable<V>>,
    args: unknown,
    info: Info,
  ) => Promise<unknown> | unknown
}

/** CreateSpec records the Quickstart object key and optional seed mutation name. */
export interface CreateSpec {
  readonly key: string
  readonly seed?: string
}

/** AppDeclarationData holds the runtime representation of a chained App declaration. */
export interface AppDeclarationData {
  readonly format: number
  readonly options: AppOptions<Collections>
  readonly mutations: ReadonlyMap<string, MutationEntry>
  readonly queries: ReadonlyMap<string, QueryEntry>
  readonly createSpec?: CreateSpec
  toAppDefinition(): AppDefinition<Schema>
  getQueryDefinition(
    name: string,
  ): QueryDefinition<Schema, Validator, unknown> | undefined
  getRowsQueryDefinition(
    collectionName: string,
  ): QueryDefinition<Schema, Validator, Row<unknown>[]>
}

const nullInput = z.null()
const anyOutput = z.unknown()
const rowsInput = z.object({ prefix: z.string().optional() })

// buildReadDb adapts a snapshot QueryContext into named ReadTable objects.
function buildReadDb(
  collections: Collections,
  context: QueryContext<Schema>,
): Record<string, ReadTable<V>> {
  const db: Record<string, ReadTable<V>> = {}
  for (const name of Object.keys(collections)) {
    const col = context.collection(name)
    db[name] = {
      get: (key) => col.get(key),
      all: async (prefix) => [
        ...(await col.scan(prefix !== undefined ? { prefix } : {})),
      ],
    }
  }
  return db
}

// buildWriteDb adapts a MutationContext into named Table objects with update and putIfAbsent.
function buildWriteDb(
  collections: Collections,
  context: MutationContext<Schema, Principal>,
): Record<string, Table<V>> {
  const db: Record<string, Table<V>> = {}
  for (const name of Object.keys(collections)) {
    const col = context.collection(name) as TransactionCollection<V>
    db[name] = {
      get: (key) => col.get(key),
      all: async (prefix) => [
        ...(await col.scan(prefix !== undefined ? { prefix } : {})),
      ],
      put: (key, value) => col.put(key, value),
      delete: (key) => col.delete(key),
      update: async (key, fn) => {
        // Read the existing record, apply fn, and persist the updated value.
        const current = await col.get(key)
        if (current === undefined) {
          throw new SyncError('VALIDATION', `Record "${key}" was not found`)
        }
        const next = fn(current)
        await col.put(key, next)
        const stored = await col.get(key)
        return stored === undefined ? next : stored
      },
      putIfAbsent: async (key, value) => {
        const existing = await col.get(key)
        if (existing !== undefined) return false
        await col.put(key, value)
        return true
      },
    }
  }
  return db
}

// createHandle constructs an immutable App handle backed by the accumulated declaration state.
function createHandle<
  C extends Collections,
  M extends Record<string, [unknown, unknown]>,
  Q extends Record<string, [unknown, unknown]>,
>(
  options: AppOptions<C>,
  mutations: ReadonlyMap<string, MutationEntry>,
  queries: ReadonlyMap<string, QueryEntry>,
  createSpec: CreateSpec | undefined,
): App<C, M, Q> {
  // Cache compiled sync definitions so repeated attaches share identical object references.
  let cachedAppDef: AppDefinition<Schema> | undefined
  const cachedQueries = new Map<
    string,
    QueryDefinition<Schema, Validator, unknown>
  >()
  const cachedRowsQueries = new Map<
    string,
    QueryDefinition<Schema, Validator, Row<unknown>[]>
  >()

  // Compile the lower-level AppDefinition from the declared collections and mutations.
  const toAppDefinition = (): AppDefinition<Schema> => {
    // Return the cached AppDefinition when already compiled.
    if (cachedAppDef) return cachedAppDef
    const mutationSchemas: Record<
      string,
      { input: Validator; output: Validator }
    > = {}
    const mutationHandlers: Record<
      string,
      (
        context: MutationContext<Schema, Principal>,
        input: unknown,
      ) => Promise<unknown>
    > = {}
    for (const [name, entry] of mutations) {
      mutationSchemas[name] = { input: entry.input, output: anyOutput }
      mutationHandlers[name] = async (context, input) => {
        const db = buildWriteDb(options.collections, context)
        const info: Info = {
          principal: context.principal.subject,
          signal: context.signal,
        }
        const result = await entry.run(
          db,
          entry.hasInput ? input : undefined,
          info,
        )
        return result === undefined ? null : result
      }
    }
    cachedAppDef = defineSyncApp(
      {
        id: options.id,
        version: options.version,
        collections: options.collections,
        mutations: mutationSchemas,
      },
      mutationHandlers as never,
    ) as unknown as AppDefinition<Schema>
    return cachedAppDef
  }

  // Compile a named query definition on demand against the app schema.
  const getQueryDefinition = (
    name: string,
  ): QueryDefinition<Schema, Validator, unknown> | undefined => {
    // Reuse a compiled query definition or build one from the registered handler.
    const existing = cachedQueries.get(name)
    if (existing) return existing
    const entry = queries.get(name)
    if (!entry) return undefined
    const def = defineQuery(toAppDefinition().schema, {
      name,
      input: entry.input,
      evaluate: async (context, args) => {
        const db = buildReadDb(options.collections, context)
        const info: Info = {
          principal: '',
          signal: new AbortController().signal,
        }
        return entry.run(db, entry.hasInput ? args : undefined, info)
      },
    })
    cachedQueries.set(name, def)
    return def
  }

  // Compile a built-in full-collection live query for useRows.
  const getRowsQueryDefinition = (
    collectionName: string,
  ): QueryDefinition<Schema, Validator, Row<unknown>[]> => {
    // Reuse a compiled collection scan query or build one on demand.
    const existing = cachedRowsQueries.get(collectionName)
    if (existing) return existing
    const def = defineQuery(toAppDefinition().schema, {
      name: `__rows:${collectionName}`,
      input: rowsInput,
      evaluate: async (context, args) => {
        const prefix = (args as { prefix?: string }).prefix
        return [
          ...(await context
            .collection(collectionName)
            .scan(prefix !== undefined ? { prefix } : {})),
        ]
      },
    })
    cachedRowsQueries.set(collectionName, def)
    return def
  }

  // Package the runtime metadata carried behind APP_DECLARATION_SYMBOL.
  const data: AppDeclarationData = {
    format: APP_DECLARATION_FORMAT,
    options,
    mutations,
    queries,
    createSpec,
    toAppDefinition,
    getQueryDefinition,
    getRowsQueryDefinition,
  }

  // Assemble the frozen chained handle carrying the hidden declaration metadata.
  const handle = {
    id: options.id,
    [APP_DECLARATION_SYMBOL]: data,
    mutation(
      name: string,
      inputOrRun: V | Handler<Db<C>, unknown, unknown>,
      maybeRun?: Handler<Db<C>, unknown, unknown>,
    ) {
      // Clone the mutation map with the new entry and return a new immutable handle.
      const hasInput = maybeRun !== undefined
      const input = hasInput ? (inputOrRun as V) : nullInput
      const run = (hasInput ? maybeRun : inputOrRun) as MutationEntry['run']
      const next = new Map(mutations)
      next.set(name, { input, hasInput, run })
      return createHandle(options, next, queries, createSpec)
    },
    query(
      name: string,
      inputOrRun: V | Handler<ReadDb<C>, unknown, unknown>,
      maybeRun?: Handler<ReadDb<C>, unknown, unknown>,
    ) {
      // Clone the query map with the new entry and return a new immutable handle.
      const hasInput = maybeRun !== undefined
      const input = hasInput ? (inputOrRun as V) : nullInput
      const run = (hasInput ? maybeRun : inputOrRun) as QueryEntry['run']
      const next = new Map(queries)
      next.set(name, { input, hasInput, run })
      return createHandle(options, mutations, next, createSpec)
    },
    create(key: string, seed?: string) {
      return createHandle(options, mutations, queries, { key, seed })
    },
  }
  return Object.freeze(handle) as unknown as App<C, M, Q>
}

/** defineApp starts a chained Space app declaration for collections, mutations, and queries. */
export function defineApp<const C extends Collections>(
  options: AppOptions<C>,
): App<C> {
  return createHandle(options, new Map(), new Map(), undefined)
}

/** fail rejects a mutation with a validation message shown to the user. */
export function fail(message: string): never {
  throw new SyncError('VALIDATION', message)
}

/** readAppDeclaration validates and extracts the runtime declaration metadata from an App handle. */
export function readAppDeclaration(app: unknown): AppDeclarationData {
  if (!app || typeof app !== 'object' || !(APP_DECLARATION_SYMBOL in app)) {
    throw new SyncError('VALIDATION', 'Expected a Space app declaration')
  }
  const data = (app as Record<symbol, unknown>)[
    APP_DECLARATION_SYMBOL
  ] as AppDeclarationData
  if (!data || data.format !== APP_DECLARATION_FORMAT) {
    throw new SyncError(
      'VALIDATION',
      `Unsupported Space app declaration format: ${String(data?.format)}`,
    )
  }
  return data
}
