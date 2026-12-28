import { LuGitBranch } from 'react-icons/lu'

import type { Resource } from '@aptre/bldr-sdk/hooks/useResource.js'
import { readObjectUses } from '@s4wave/sdk/flowgraph/object-uses.js'
import type { IWorldState } from '@s4wave/sdk/world/world-state.js'
import { useWorldQuery } from '@s4wave/web/hooks/useWorldQuery.js'

/**
 * ObjectFlowgraphs lists the Flowgraph nodes that use an object, each opening
 * its graph at that node. An object no graph uses shows nothing. Opening one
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
  return (
    <section aria-label="Flowgraphs" className="px-3 py-2 text-xs">
      <h3 className="text-muted-foreground mb-1 font-medium">Flowgraphs</h3>
      <ul className="flex flex-col">
        {uses.value.map((use) => (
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
        ))}
      </ul>
    </section>
  )
}
