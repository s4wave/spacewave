import { useMemo } from 'react'

import type { Resource } from '@aptre/bldr-sdk/hooks/useResource.js'
import { useStreamingResource } from '@aptre/bldr-sdk/hooks/useStreamingResource.js'
import type { IWorldState } from '@s4wave/sdk/world/world-state.js'
import {
  GraphEdgeBucketDirection,
  type TypeCountEntry,
} from '@s4wave/sdk/world/world.pb.js'
import { useWorldQuery } from '@s4wave/web/hooks/useWorldQuery.js'
import {
  listObjectLevel,
  objectLevelPrefix,
  openKeyParents,
  type ObjectTreeNode,
  type ObjectTypeMetadataById,
} from '@s4wave/web/space/object-tree.js'
import {
  useTreeLevels,
  type LevelActions,
  type ReadLevel,
  type TreeLevels,
} from '@s4wave/web/space/tree-levels.js'
import type { TreeNode } from '@s4wave/web/ui/tree/TreeNode.js'

import {
  applyTypeCounts,
  groupRelations,
  objectName,
  relationEndKeys,
  visibleTypeCounts,
  type BrowserNav,
  type BrowserScreen,
  type BrowserState,
  type Grouping,
  type RelationGroup,
  type TypeCounts,
} from './object-browser.js'

// The object browser's reads: the type counts every view keeps, and the one
// read the current view opens while it is on screen.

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

// BrowseTree is the browse tree's read. By type, it is the type counts and
// the objects under each open type; by key, the key groups and objects under
// the root and each open group. Each level is keyed by its parent's node ID,
// the root by ''.
export type BrowseTree =
  | {
      grouping: 'types'
      types: TypeRow[]
      levels: TreeLevels<ObjectTreeNode>
    }
  | { grouping: 'keys'; levels: TreeLevels<ObjectTreeNode> }

// BrowserData is what the current view read.
export type BrowserData =
  | { view: 'tree'; tree: BrowseTree }
  | { view: 'search'; groups: SearchGroup[] }
  | { view: 'object'; object: ObjectDetail | null }

// TreeExpansion is the expanded nodes of each grouping's tree.
export type TreeExpansion = Record<Grouping, ReadonlySet<string>>

// typeNodePrefix starts the browse tree's ID of a type row, and
// objectNodePrefix of an object row under it, so a type and an object of the
// same name, such as the canvas type and an object keyed canvas, stay apart.
const typeNodePrefix = 'type:'
const objectNodePrefix = 'object:'

// typeNodeId is the browse tree's node ID of a type row.
export function typeNodeId(typeId: string): string {
  return typeNodePrefix + typeId
}

// objectRowNode is an object's row under its type: its name and declared
// state.
export function objectRowNode(row: ObjectRow): TreeNode<ObjectTreeNode> {
  return {
    id: objectNodePrefix + row.objectKey,
    name: objectName(row),
    detail: row.state || undefined,
    data: {
      objectKey: row.objectKey,
      objectType: row.typeId,
      isVirtual: false,
    },
  }
}

// idleWorld stands in for the World while a view is closed: a stream on it
// never opens.
const idleWorld: Resource<IWorldState> = {
  value: null,
  loading: false,
  error: null,
  retry: () => {},
}

// useBrowserRead reads what the current view shows. Every view keeps the
// type counts, which give the visible total; each other read opens only while
// its view is on screen, and the tree reads only the levels a person can see.
export function useBrowserRead(
  world: Resource<IWorldState>,
  state: BrowserState,
  expanded: TreeExpansion,
  metadataById?: ObjectTypeMetadataById,
) {
  const { nav, grouping } = state
  const counts = useTypeCounts(world)
  const { types, total } = useMemo(
    () => visibleTypeCounts(counts.value ?? new Map()),
    [counts.value],
  )

  const tree = useTreeRead(
    nav.view === 'tree' ? world : idleWorld,
    grouping,
    counts,
    types,
    expanded,
    metadataById,
  )
  const query = nav.view === 'search' ? nav.query.trim() : ''
  const typeIds = useMemo(
    () => types.map((t) => t.typeId ?? '').toSorted(),
    [types],
  )
  const search = useSearch(query ? world : idleWorld, query, typeIds)

  const objectKey = nav.view === 'object' ? nav.objectKey : ''
  const object = useObjectDetail(objectKey ? world : idleWorld, objectKey)

  const read = viewRead(nav.view, { tree, search, object })
  const load = readLoad(read.resource)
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

  return {
    screen,
    data: load === 'ready' ? read.data : null,
    error: (read.resource.error ?? world.error)?.message,
    retry: () => {
      if (world.error) world.retry()
      else read.resource.retry()
    },
    levelActions: tree.actions,
  }
}

// ViewRead is the read behind the current view: the resource whose state is
// the view's load, and what the view shows once it is ready.
interface ViewRead {
  resource: Resource<unknown>
  data: BrowserData | null
}

// viewRead picks the current view's read. The tree's load is the type counts
// by type and the root level by key; its levels below load on their own rows.
function viewRead(
  view: BrowserNav['view'],
  reads: {
    tree: TreeRead
    search: Resource<SearchGroup[]>
    object: Resource<{ object: ObjectDetail | null }>
  },
): ViewRead {
  const { search, object } = reads
  switch (view) {
    case 'tree':
      return {
        resource: reads.tree.resource,
        data: { view, tree: reads.tree.tree },
      }
    case 'search':
      return {
        resource: search,
        data: search.value ? { view, groups: search.value } : null,
      }
    case 'object':
      return {
        resource: object,
        data: object.value ? { view, object: object.value.object } : null,
      }
  }
}

// TreeRead is the tree's read: the tree, the resource whose state is its
// load, and its levels' presses.
interface TreeRead {
  tree: BrowseTree
  resource: Resource<unknown>
  actions: LevelActions
}

// useTreeRead reads the tree in its grouping while world is open. Its load is
// the type counts by type and the root level by key; the levels below load
// on their own rows.
function useTreeRead(
  world: Resource<IWorldState>,
  grouping: Grouping,
  counts: Resource<TypeCounts>,
  types: readonly TypeCountEntry[],
  expanded: TreeExpansion,
  metadataById?: ObjectTypeMetadataById,
): TreeRead {
  const byType = grouping === 'types'
  const typeLevels = useTypeLevels(byType ? world : idleWorld, expanded.types)
  const keyLevels = useKeyLevels(
    byType ? idleWorld : world,
    expanded.keys,
    metadataById,
  )
  const tree = useMemo(
    () => browseTree(grouping, types, typeLevels.levels, keyLevels.levels),
    [grouping, types, typeLevels.levels, keyLevels.levels],
  )
  return byType
    ? { tree, resource: counts, actions: typeLevels.actions }
    : {
        tree,
        resource: rootLevel(keyLevels.resource),
        actions: keyLevels.actions,
      }
}

// browseTree is the tree's read in its grouping.
function browseTree(
  grouping: Grouping,
  types: readonly TypeCountEntry[],
  typeLevels: TreeLevels<ObjectTreeNode> | null,
  keyLevels: TreeLevels<ObjectTreeNode> | null,
): BrowseTree {
  if (grouping === 'keys') {
    return { grouping, levels: keyLevels ?? new Map() }
  }
  return {
    grouping,
    types: types.map((t) => ({
      typeId: t.typeId ?? '',
      count: Number(t.count ?? 0n),
    })),
    levels: typeLevels ?? new Map(),
  }
}

// readLoad is the load state of a view's read.
function readLoad(read: Resource<unknown>): BrowserScreen['load'] {
  if (read.error) return 'failed'
  return read.value === null || read.value === undefined ? 'loading' : 'ready'
}

// rootLevel is the key tree's root level as the view's read: failed when the
// root could not be read, so the screen offers Retry in place of the tree.
function rootLevel(
  resource: Resource<TreeLevels<ObjectTreeNode>>,
): Resource<unknown> {
  const root = resource.value?.get('')
  if (root?.state !== 'failed') return resource
  return {
    value: null,
    loading: false,
    error: new Error(root.error),
    last: resource.value,
    retry: resource.retry,
  }
}

// useTypeLevels reads the objects under each expanded type, a page at a time,
// with the titles and states their types declare.
function useTypeLevels(
  world: Resource<IWorldState>,
  expandedIds: ReadonlySet<string>,
) {
  const parentIds = useMemo(
    () =>
      Array.from(expandedIds)
        .filter((id) => id.startsWith(typeNodePrefix))
        .toSorted(),
    [expandedIds],
  )
  return useTreeLevels(world, parentIds, readTypeLevel, [])
}

// readTypeLevel reads the objects of the type a type row names.
const readTypeLevel: ReadLevel<ObjectTreeNode> = async (
  state,
  parentId,
  limit,
  signal,
) => {
  const typeId = parentId.slice(typeNodePrefix.length)
  const page = await state.listObjectsWithTypePage(
    typeId,
    { limit, declared: true },
    signal,
  )
  const keys = page.objectKeys ?? []
  return {
    nodes: keys.map((objectKey, i) =>
      objectRowNode({
        objectKey,
        typeId,
        title: page.titles?.[i] ?? '',
        state: page.states?.[i] ?? '',
      }),
    ),
    more: !!page.more,
  }
}

// useKeyLevels reads the root of the key tree and the level under each open
// key group.
function useKeyLevels(
  world: Resource<IWorldState>,
  expandedIds: ReadonlySet<string>,
  metadataById?: ObjectTypeMetadataById,
) {
  const parentIds = useMemo(() => openKeyParents(expandedIds), [expandedIds])
  const read = useMemo(
    (): ReadLevel<ObjectTreeNode> => (state, parentId, limit, signal) =>
      listObjectLevel(
        state,
        objectLevelPrefix(parentId),
        limit,
        metadataById,
        signal,
      ),
    [metadataById],
  )
  return useTreeLevels(world, parentIds, read, [read])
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
