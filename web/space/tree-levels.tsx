import { useCallback, useMemo, useState } from 'react'
import { LuEllipsis, LuRotateCw } from 'react-icons/lu'

import type { Resource } from '@aptre/bldr-sdk/hooks/useResource.js'
import { resourceContent } from '@aptre/bldr-sdk/hooks/index.js'
import type { IWorldState } from '@s4wave/sdk/world/world-state.js'
import { useWorldQuery } from '@s4wave/web/hooks/useWorldQuery.js'
import { isExpandable, type TreeNode } from '@s4wave/web/ui/tree/TreeNode.js'

// A lazy tree reads one level per open parent: the root, and the children of
// each expanded node. Each level is a page of nodes that grows by a page on
// Show more, and fails alone, so one unreadable level shows its own Retry
// while the rest of the tree stays.

// treeLevelPageSize is how many nodes a level reads at a time.
export const treeLevelPageSize = 200

// LevelPage is one read of a level: its first nodes, and whether more follow.
export interface LevelPage<T> {
  nodes: TreeNode<T>[]
  more: boolean
}

// TreeLevel is a level's read: its page, or why it failed.
export type TreeLevel<T> =
  | ({ state: 'ready' } & LevelPage<T>)
  | { state: 'failed'; error: string }

// TreeLevels maps each read parent's node ID to its level. The root is ''.
export type TreeLevels<T> = ReadonlyMap<string, TreeLevel<T>>

// ReadLevel reads at most limit nodes under the parent node with this ID.
export type ReadLevel<T> = (
  state: IWorldState,
  parentId: string,
  limit: number,
  signal: AbortSignal,
) => Promise<LevelPage<T>>

// LevelActions are the presses of a level's status rows.
export interface LevelActions {
  // more reads one more page of the level under parentId.
  more: (parentId: string) => void
  // retry reads every level again.
  retry: () => void
}

// useTreeLevels follows the level under each of parentIds, again on each
// World revision. Levels already read stay on screen while a newly opened one
// reads. Each revision reads every open level, so a caller passes only the
// parents a person can see: a collapsed subtree costs nothing.
export function useTreeLevels<T>(
  world: Resource<IWorldState>,
  parentIds: readonly string[],
  read: ReadLevel<T>,
  deps: readonly unknown[],
): {
  // levels is null until the first read settles.
  levels: TreeLevels<T> | null
  resource: Resource<TreeLevels<T>>
  actions: LevelActions
} {
  const [limits, setLimits] = useState<ReadonlyMap<string, number>>(
    () => new Map(),
  )
  const key = parentIds.join('\n')
  const resource = useWorldQuery(
    world,
    async (state, signal) => {
      const reads = await Promise.allSettled(
        parentIds.map((id) =>
          read(state, id, limits.get(id) ?? treeLevelPageSize, signal),
        ),
      )
      return new Map(
        reads.map((r, i): [string, TreeLevel<T>] => [
          parentIds[i],
          r.status === 'fulfilled'
            ? { state: 'ready', ...r.value }
            : { state: 'failed', error: errorText(r.reason) },
        ]),
      )
    },
    // parentIds is keyed by its joined IDs, so a new array of the same
    // parents keeps the watch.
    // eslint-disable-next-line react-hooks/exhaustive-deps
    [key, limits, ...deps],
    { keepWhileLoading: true },
  )

  const more = useCallback((parentId: string) => {
    setLimits((prev) =>
      new Map(prev).set(
        parentId,
        (prev.get(parentId) ?? treeLevelPageSize) + treeLevelPageSize,
      ),
    )
  }, [])
  const { retry } = resource
  const actions = useMemo(() => ({ more, retry }), [more, retry])

  return { levels: resourceContent(resource) ?? null, resource, actions }
}

// errorText is a failure's message.
function errorText(reason: unknown): string {
  return reason instanceof Error ? reason.message : String(reason)
}

// levelNodes returns the nodes under parentId with the level under each
// expanded node nested inside it, and a status row where a level is not a
// plain page: placeholder rows while it reads, Retry when it failed, No items
// when it is empty, and Show more after a page with more behind it. expected
// is how many items the level holds, when the parent knows.
export function levelNodes<T>(
  parentId: string,
  levels: TreeLevels<T>,
  expandedIds: ReadonlySet<string>,
  actions: LevelActions,
  expected?: number,
): TreeNode<T>[] {
  const level = levels.get(parentId)
  if (!level) return loadingNodes(parentId, expected)
  if (level.state === 'failed') {
    return [
      statusNode(parentId, 'failed', 'Could not read: ' + level.error, {
        run: actions.retry,
        label: 'Retry',
        icon: <LuRotateCw />,
      }),
    ]
  }
  if (!level.nodes.length) return [statusNode(parentId, 'empty', 'No items')]

  const nodes = nestLevels(level.nodes, levels, expandedIds, actions)
  if (level.more) {
    nodes.push(
      statusNode(parentId, 'more', 'Show more', {
        run: () => actions.more(parentId),
        label: 'Show more',
        icon: <LuEllipsis />,
      }),
    )
  }
  return nodes
}

// nestLevels puts the level under each expanded node of nodes inside it.
export function nestLevels<T>(
  nodes: readonly TreeNode<T>[],
  levels: TreeLevels<T>,
  expandedIds: ReadonlySet<string>,
  actions: LevelActions,
): TreeNode<T>[] {
  return nodes.map((node) =>
    isExpandable(node) && expandedIds.has(node.id)
      ? {
          ...node,
          children: levelNodes(
            node.id,
            levels,
            expandedIds,
            actions,
            node.expected,
          ),
        }
      : node,
  )
}

// maxPlaceholders caps a loading level's placeholder rows: enough to show the
// list's shape, few enough that the first page replaces them in place.
const maxPlaceholders = 5

// loadingNodes are a reading level's placeholder rows: as many as the level
// is expected to hold up to maxPlaceholders, else three. The first keeps the
// loading row's ID, and each is named Loading for assistive technology.
function loadingNodes<T>(parentId: string, expected?: number): TreeNode<T>[] {
  const count = Math.max(1, Math.min(expected ?? 3, maxPlaceholders))
  return Array.from({ length: count }, (_, i) => ({
    ...statusNode<T>(parentId, i ? 'loading' + i : 'loading', 'Loading'),
    placeholder: i,
  }))
}

// statusNode builds a level's status row, which carries no data. Its ID joins
// the parent's with an ellipsis and its kind. A row with a command runs it on a
// click or Enter.
function statusNode<T>(
  parentId: string,
  kind: string,
  name: string,
  command?: { run: () => void; label: string; icon: React.ReactNode },
): TreeNode<T> {
  return {
    id: parentId + '…' + kind,
    name,
    muted: true,
    onActivate: command?.run,
    icons: command
      ? [{ icon: command.icon, tooltip: command.label, onClick: command.run }]
      : undefined,
  }
}
