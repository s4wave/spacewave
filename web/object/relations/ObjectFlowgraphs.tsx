import { useMemo, useReducer } from 'react'
import { LuChevronDown, LuChevronRight, LuGitBranch } from 'react-icons/lu'

import type { Resource } from '@aptre/bldr-sdk/hooks/useResource.js'
import {
  readObjectUses,
  type ObjectUse,
} from '@s4wave/sdk/flowgraph/object-uses.js'
import type { IWorldState } from '@s4wave/sdk/world/world-state.js'
import { useWorldQuery } from '@s4wave/web/hooks/useWorldQuery.js'

import {
  groupObjectUseBranches,
  initialObjectFlowgraphsState,
  reduceObjectFlowgraphs,
} from './object-flowgraphs-state.js'

/**
 * ObjectFlowgraphs lists the authorized Flowgraph branches that use an object,
 * expanding one branch at a time to reveal matched nodes and any multi-replica
 * Device copies. An object no authorized graph uses shows nothing. Opening one
 * starts nothing.
 */
export function ObjectFlowgraphs({
  world,
  objectKey,
  onOpenObject,
}: {
  world: Resource<IWorldState>
  objectKey: string
  // onOpenObject opens an object route; absent where none can open.
  onOpenObject?: (route: string) => void
}) {
  const uses = useWorldQuery(
    world,
    (state, signal) => readObjectUses(state, objectKey, signal),
    [objectKey],
  )
  if (uses.error) {
    return (
      <p role="alert" className="text-error-text px-3 py-2 text-xs">
        Could not read the Flowgraphs: {uses.error.message}
      </p>
    )
  }
  if (!uses.value?.length) return null
  return <ObjectFlowgraphsList uses={uses.value} onOpenObject={onOpenObject} />
}

/**
 * ObjectFlowgraphsList renders authorized ObjectUse matches grouped by
 * Flowgraph branch with one-branch-at-a-time expansion.
 */
export function ObjectFlowgraphsList({
  uses,
  onOpenObject,
}: {
  uses: readonly ObjectUse[]
  onOpenObject?: (route: string) => void
}) {
  const branches = useMemo(() => groupObjectUseBranches(uses), [uses])
  const [state, dispatch] = useReducer(
    reduceObjectFlowgraphs,
    initialObjectFlowgraphsState,
  )
  if (branches.length === 0) return null

  return (
    <section aria-label="Flowgraphs" className="px-3 py-2 text-xs">
      <h3 className="text-muted-foreground mb-1 font-medium">Flowgraphs</h3>
      <ul className="flex flex-col gap-0.5">
        {branches.map((branch) => {
          const singleDirect =
            branches.length === 1 &&
            branch.nodes.length === 1 &&
            branch.nodes[0]!.deviceKeys.length <= 1
          if (singleDirect) {
            const use = branch.nodes[0]!
            return (
              <li key={`${use.flowgraphKey}/${use.nodeId}`}>
                <button
                  type="button"
                  disabled={!onOpenObject}
                  title={`Open ${use.flowgraphKey} at ${use.nodeId}`}
                  onClick={() =>
                    onOpenObject?.(`${use.flowgraphKey}/-/node/${use.nodeId}`)
                  }
                  className="focus-ring text-foreground-alt hover:bg-foreground/5 hover:text-foreground flex h-7 w-full items-center gap-2 rounded text-start transition-colors"
                >
                  <LuGitBranch aria-hidden className="size-3.5 shrink-0" />
                  <span className="min-w-0 truncate">
                    {use.flowgraphName || use.flowgraphKey}
                  </span>
                  <span className="text-muted-foreground ms-auto shrink-0 truncate">
                    {use.placed ? `Runs ${use.nodeId}` : use.nodeId}
                  </span>
                </button>
              </li>
            )
          }

          const expanded = state.expandedBranchKey === branch.flowgraphKey
          return (
            <li key={branch.flowgraphKey} className="flex flex-col">
              <button
                type="button"
                aria-expanded={expanded}
                onClick={() =>
                  dispatch({
                    type: 'toggle',
                    flowgraphKey: branch.flowgraphKey,
                  })
                }
                className="focus-ring text-foreground-alt hover:bg-foreground/5 hover:text-foreground flex h-7 w-full items-center gap-1.5 rounded text-start transition-colors"
              >
                {expanded ? (
                  <LuChevronDown aria-hidden className="size-3.5 shrink-0" />
                ) : (
                  <LuChevronRight aria-hidden className="size-3.5 shrink-0" />
                )}
                <LuGitBranch aria-hidden className="size-3.5 shrink-0" />
                <span className="min-w-0 truncate">
                  {branch.flowgraphName || branch.flowgraphKey}
                </span>
                <span className="text-muted-foreground ms-auto shrink-0">
                  {branch.nodes.length}{' '}
                  {branch.nodes.length === 1 ? 'node' : 'nodes'}
                </span>
              </button>
              {expanded ? (
                <ul
                  aria-label={`${branch.flowgraphName || branch.flowgraphKey} nodes`}
                  className="border-foreground/10 ms-3 flex flex-col gap-0.5 border-s ps-2"
                >
                  {branch.nodes.map((use) => (
                    <li
                      key={`${use.flowgraphKey}/${use.nodeId}`}
                      className="flex flex-col"
                    >
                      <button
                        type="button"
                        disabled={!onOpenObject}
                        title={`Open ${use.flowgraphKey} at ${use.nodeId}`}
                        onClick={() =>
                          onOpenObject?.(
                            `${use.flowgraphKey}/-/node/${use.nodeId}`,
                          )
                        }
                        className="focus-ring text-foreground-alt hover:bg-foreground/5 hover:text-foreground flex h-7 w-full items-center gap-2 rounded px-1 text-start transition-colors"
                      >
                        <span className="min-w-0 truncate font-medium">
                          {use.placed ? `Runs ${use.nodeId}` : use.nodeId}
                        </span>
                        {use.deviceKeys.length > 1 ? (
                          <span className="text-muted-foreground ms-auto shrink-0">
                            {use.deviceKeys.length} replicas
                          </span>
                        ) : null}
                      </button>
                      {use.deviceKeys.length > 1 ? (
                        <ul
                          aria-label={`${use.nodeId} replicas`}
                          className="text-muted-foreground ms-2 flex flex-col gap-0.5 pb-1"
                        >
                          {use.deviceKeys.map((devKey) => (
                            <li key={devKey} className="truncate font-mono">
                              <button
                                type="button"
                                disabled={!onOpenObject}
                                onClick={() => onOpenObject?.(devKey)}
                                className="focus-ring hover:text-foreground truncate text-start transition-colors"
                              >
                                {devKey}
                              </button>
                            </li>
                          ))}
                        </ul>
                      ) : null}
                    </li>
                  ))}
                </ul>
              ) : null}
            </li>
          )
        })}
      </ul>
    </section>
  )
}
