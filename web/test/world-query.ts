import { useEffect, useState, type DependencyList } from 'react'
import type { Resource } from '@aptre/bldr-sdk/hooks/useResource.js'

import type { IWorldState } from '@s4wave/sdk/world/world-state.js'
import type {
  ListObjectsRequest,
  TypeCountEntry,
} from '@s4wave/sdk/world/world.pb.js'
import type { WorldQuery } from '@s4wave/sdk/world/world-query.js'

// TypedObject is a seeded World object for a fake World.
export interface TypedObject {
  objectKey: string
  objectType: string
  // internal marks the object's type internal in the type counts.
  internal?: boolean
}

// typedObjectsWorld answers type queries from a fixed object list. Getting
// objects is a function so a test can reseed between renders.
export function typedObjectsWorld(getObjects: () => TypedObject[]) {
  return {
    listObjectsWithType: (typeID: string) =>
      Promise.resolve(
        getObjects()
          .filter((obj) => obj.objectType === typeID)
          .map((obj) => obj.objectKey),
      ),
  } as Partial<IWorldState> as IWorldState
}

// listingWorld answers listing pages, type pages and type counts from an
// object list, grouping keys when a request has a delimiter. Getting objects
// may be a function so a test can reseed between renders. Its small pages
// exercise cursors.
export function listingWorld(
  objects: TypedObject[] | (() => TypedObject[]),
  pageSize = 2,
): IWorldState {
  const list = () => (typeof objects === 'function' ? objects() : objects)
  return {
    listTypeCounts: () => {
      const counts = new Map<string, TypeCountEntry>()
      for (const { objectType: typeId, internal } of list()) {
        if (!typeId) continue
        const entry = counts.get(typeId) ?? { typeId, count: 0n, internal }
        entry.count = (entry.count ?? 0n) + 1n
        counts.set(typeId, entry)
      }
      return Promise.resolve(Array.from(counts.values()))
    },
    listObjects: ({
      prefix = '',
      delimiter = '',
      startAfter = '',
      limit = 0,
    }: ListObjectsRequest) => {
      const sorted = list().toSorted((a, b) =>
        a.objectKey < b.objectKey ? -1 : 1,
      )

      // Collapse each key below the next delimiter into its group.
      const entries: { key: string; object?: TypedObject }[] = []
      for (const object of sorted) {
        if (!object.objectKey.startsWith(prefix)) continue
        const rest = object.objectKey.slice(prefix.length)
        const i = delimiter ? rest.indexOf(delimiter) : -1
        const key =
          i < 0
            ? object.objectKey
            : prefix + rest.slice(0, i + delimiter.length)
        if (key <= startAfter || entries.at(-1)?.key === key) continue
        entries.push(i < 0 ? { key, object } : { key })
      }

      const page = entries.slice(0, Math.min(limit, pageSize))
      return Promise.resolve({
        objects: page.flatMap(({ object }) =>
          object
            ? [{ objectKey: object.objectKey, typeId: object.objectType }]
            : [],
        ),
        prefixes: page.flatMap(({ key, object }) => (object ? [] : [key])),
        more: entries.length > page.length,
      })
    },
    listObjectsWithTypePage: (typeId: string, { limit = 0 }) => {
      const keys = list()
        .filter((object) => object.objectType === typeId)
        .map((object) => object.objectKey)
        .toSorted()
      const page = keys.slice(0, Math.min(limit, pageSize))
      return Promise.resolve({
        objectKeys: page,
        more: keys.length > page.length,
      })
    },
  } as Partial<IWorldState> as IWorldState
}

// keysWorld answers listing pages from a key list with no types.
export function keysWorld(
  keys: string[] | (() => string[]),
  pageSize = 2,
): IWorldState {
  const typed = (list: string[]) =>
    list.map((objectKey) => ({ objectKey, objectType: '' }))
  return listingWorld(
    typeof keys === 'function' ? () => typed(keys()) : typed(keys),
    pageSize,
  )
}

// useFakeWorldQuery stands in for useWorldQuery: it runs the query against
// world when deps change and settles to its answer.
export function useFakeWorldQuery<T>(
  world: IWorldState,
  query: WorldQuery<T>,
  deps: DependencyList,
): Resource<T> {
  const [value, setValue] = useState<T | null>(null)
  useEffect(() => {
    void query(world, new AbortController().signal).then(setValue)
    // eslint-disable-next-line react-hooks/exhaustive-deps
  }, [world, ...deps])
  return { value, loading: value === null, error: null, retry: () => {} }
}
