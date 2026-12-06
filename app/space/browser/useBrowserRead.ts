import { useMemo, useState } from 'react'

import type { Resource } from '@aptre/bldr-sdk/hooks/useResource.js'
import { useStreamingResource } from '@aptre/bldr-sdk/hooks/useStreamingResource.js'
import type { IWorldState } from '@s4wave/sdk/world/world-state.js'
import {
  GraphEdgeBucketDirection,
  type TypeCountEntry,
} from '@s4wave/sdk/world/world.pb.js'
import { useWorldQuery } from '@s4wave/web/hooks/useWorldQuery.js'

import {
  applyTypeCounts,
  groupRelations,
  relationEndKeys,
  visibleTypeCounts,
  type BrowserNav,
  type BrowserScreen,
  type RelationGroup,
  type TypeCounts,
} from './object-browser.js'

// The object browser's reads: the type counts every view keeps, and the one
// read the current view opens while it is on screen.

// objectPage is how many objects a type's list adds per Show more.
const objectPage = 100

// searchPage is how many matches search reads from each type.
const searchPage = 25

// relationLimit bounds the relations read in each direction of one object.
export const relationLimit = 200

// ObjectRow is one object of a list: its key and type, and the title and
// state its type declares, each empty when it declares none.
export interface ObjectRow {
  objectKey: string
  typeId: string
  title: string
  state: string
}

// TypeRow is one visible type and its count.
export interface TypeRow {
  typeId: string
  count: number
}

// SearchGroup is one type's matches.
export interface SearchGroup {
  typeId: string
  rows: ObjectRow[]
}

// ObjectDetail is the open object and its relations, or absent when another
// writer deleted it.
export interface ObjectDetail {
  objectKey: string
  typeId: string
  title: string
  // state and time are what the object's type declares, empty or absent for
  // none.
  state: string
  time?: Date
  groups: RelationGroup[]
  // truncated is set when the object has relations past the read limit.
  truncated: boolean
}

// BrowserData is what the current view read.
export type BrowserData =
  | { view: 'types'; types: TypeRow[] }
  | { view: 'objects'; rows: ObjectRow[]; more: boolean; count: number }
  | { view: 'search'; groups: SearchGroup[] }
  | { view: 'keys' }
  | { view: 'object'; object: ObjectDetail | null }

// idleWorld stands in for the World while a view is closed: a stream on it
// never opens.
const idleWorld: Resource<IWorldState> = {
  value: null,
  loading: false,
  error: null,
  retry: () => {},
}

// useBrowserRead reads what the current view shows. Every view keeps the
// type counts, which give the visible total; each other view opens its own
// read only while it is on screen.
export function useBrowserRead(world: Resource<IWorldState>, nav: BrowserNav) {
  const counts = useTypeCounts(world)
  const { types, total } = useMemo(
    () => visibleTypeCounts(counts.value ?? new Map()),
    [counts.value],
  )

  const typeId = nav.view === 'objects' ? nav.typeId : ''
  const { objects, more } = useObjectList(world, typeId)

  const query = nav.view === 'search' ? nav.query.trim() : ''
  const typeIds = useMemo(
    () => types.map((t) => t.typeId ?? '').toSorted(),
    [types],
  )
  const search = useSearch(query ? world : idleWorld, query, typeIds)

  const objectKey = nav.view === 'object' ? nav.objectKey : ''
  const object = useObjectDetail(objectKey ? world : idleWorld, objectKey)

  // The view's own read decides its load; the World's error is the
  // connection.
  const reads: Record<BrowserNav['view'], Resource<unknown>> = {
    types: counts,
    keys: counts,
    objects,
    search,
    object,
  }
  const active = reads[nav.view]
  const load = readLoad(active)
  const screen: BrowserScreen = {
    view: nav.view,
    load,
    conn: world.error ? 'down' : 'up',
    target:
      nav.view === 'object' && object.value?.object === null
        ? 'deleted'
        : 'present',
    count: total,
  }
  const data =
    load === 'ready'
      ? browserData(
          nav.view,
          typeId,
          types,
          objects.value,
          search.value,
          object.value,
        )
      : null

  return {
    screen,
    data,
    error: (active.error ?? world.error)?.message,
    retry: () => {
      if (world.error) world.retry()
      else active.retry()
    },
    more,
  }
}

// readLoad is the load state of a view's read.
function readLoad(read: Resource<unknown>): BrowserScreen['load'] {
  if (read.error) return 'failed'
  return read.value === null || read.value === undefined ? 'loading' : 'ready'
}

// browserData shapes the ready read of the current view for the view.
function browserData(
  view: BrowserNav['view'],
  typeId: string,
  types: readonly TypeCountEntry[],
  objects: { rows: ObjectRow[]; more: boolean } | null | undefined,
  search: SearchGroup[] | null | undefined,
  object: { object: ObjectDetail | null } | null | undefined,
): BrowserData | null {
  switch (view) {
    case 'types':
      return {
        view: 'types',
        types: types.map((t) => ({
          typeId: t.typeId ?? '',
          count: Number(t.count ?? 0n),
        })),
      }
    case 'objects': {
      // The type's count comes from the counts every view keeps.
      const count = Number(types.find((t) => t.typeId === typeId)?.count ?? 0n)
      return objects ? { view: 'objects', ...objects, count } : null
    }
    case 'search':
      return search ? { view: 'search', groups: search } : null
    case 'keys':
      return { view: 'keys' }
    case 'object':
      return object ? { view: 'object', object: object.object } : null
  }
}

// useObjectList reads a type's objects with their titles and states. The list grows a
// page per Show more; another type starts again at one page.
function useObjectList(world: Resource<IWorldState>, typeId: string) {
  const [paging, setPaging] = useState({ typeId, pages: 1 })
  const pages = paging.typeId === typeId ? paging.pages : 1
  const objects = useWorldQuery(
    typeId ? world : idleWorld,
    async (state, signal) => {
      const page = await state.listObjectsWithTypePage(
        typeId,
        { limit: pages * objectPage, declared: true },
        signal,
      )
      const keys = page.objectKeys ?? []
      return {
        rows: keys.map((objectKey, i): ObjectRow => ({
          objectKey,
          typeId,
          title: page.titles?.[i] ?? '',
          state: page.states?.[i] ?? '',
        })),
        more: !!page.more,
      }
    },
    [typeId, pages],
  )
  return { objects, more: () => setPaging({ typeId, pages: pages + 1 }) }
}

// useTypeCounts follows the World's type counts: every count first, then the
// counts each change moves.
function useTypeCounts(world: Resource<IWorldState>): Resource<TypeCounts> {
  return useStreamingResource(
    world,
    async function* (state, signal) {
      let counts: TypeCounts = new Map()
      for await (const resp of state.watchTypeCounts(signal)) {
        counts = applyTypeCounts(counts, resp.typeCounts ?? [])
        yield counts
      }
    },
    [],
    { reconnect: true, keepWhileLoading: true },
  )
}

// useSearch reads the first page of matches of each type at once, showing
// each type's matches as they arrive. The server walks each type only as far
// as the page reads.
function useSearch(
  world: Resource<IWorldState>,
  query: string,
  typeIds: readonly string[],
): Resource<SearchGroup[]> {
  return useStreamingResource(
    world,
    async function* (state, signal) {
      const firstPage = async (typeId: string): Promise<SearchGroup> => {
        for await (const page of state.searchObjectsWithType(
          typeId,
          query,
          searchPage,
          signal,
        )) {
          const keys = page.objectKeys ?? []
          return {
            typeId,
            rows: keys.map((objectKey, i) => ({
              objectKey,
              typeId,
              title: page.titles?.[i] ?? '',
              state: page.states?.[i] ?? '',
            })),
          }
        }
        return { typeId, rows: [] }
      }
      const pending = new Map(
        typeIds.map((typeId) => [typeId, firstPage(typeId)]),
      )
      const groups: SearchGroup[] = []
      while (pending.size) {
        const group = await Promise.race(pending.values())
        pending.delete(group.typeId)
        if (!group.rows.length) continue
        groups.push(group)
        yield groups.toSorted((a, b) => a.typeId.localeCompare(b.typeId))
      }
      if (!groups.length) yield []
    },
    [query, typeIds.join('\n')],
  )
}

// useObjectDetail reads the open object, its relations and what the types
// at both ends declare from one World revision, again on each revision.
function useObjectDetail(world: Resource<IWorldState>, objectKey: string) {
  return useWorldQuery(
    world,
    async (state, signal): Promise<{ object: ObjectDetail | null }> => {
      const [listed, edges] = await Promise.all([
        state.listObjects({ prefix: objectKey, limit: 1 }, signal),
        state.listGraphEdgeBuckets([objectKey], relationLimit, {
          direction: GraphEdgeBucketDirection.BOTH,
          abortSignal: signal,
        }),
      ])
      if (listed.objects?.[0]?.objectKey !== objectKey) return { object: null }

      const bucket = edges.buckets?.[0]
      const metadata = await state.getObjectMetadataBatch(
        [objectKey, ...relationEndKeys(bucket)],
        signal,
        true,
      )
      const byKey = new Map(metadata.map((md) => [md.objectKey ?? '', md]))
      const self = byKey.get(objectKey)
      return {
        object: {
          objectKey,
          typeId: self?.typeId ?? '',
          title: self?.declaration?.title ?? '',
          state: self?.declaration?.state ?? '',
          time: self?.declaration?.time,
          groups: groupRelations(bucket, byKey),
          truncated: !!(bucket?.outgoingTruncated || bucket?.incomingTruncated),
        },
      }
    },
    [objectKey],
  )
}
