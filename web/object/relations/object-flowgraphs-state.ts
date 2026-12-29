import type { ObjectUse } from '@s4wave/sdk/flowgraph/object-uses.js'

/** ObjectFlowgraphBranch groups one authorized Flowgraph's matched nodes. */
export interface ObjectFlowgraphBranch {
  flowgraphKey: string
  flowgraphName: string
  nodes: ObjectUse[]
}

/** ObjectFlowgraphsState holds the single currently expanded Flowgraph branch. */
export interface ObjectFlowgraphsState {
  expandedBranchKey: string | null
}

/** ObjectFlowgraphsAction toggles or clears the expanded Flowgraph branch. */
export type ObjectFlowgraphsAction =
  | { type: 'toggle'; flowgraphKey: string }
  | { type: 'collapse' }

/** initialObjectFlowgraphsState starts with all branches collapsed. */
export const initialObjectFlowgraphsState: ObjectFlowgraphsState = {
  expandedBranchKey: null,
}

/**
 * reduceObjectFlowgraphs enforces expanding at most one Flowgraph branch at a
 * time: opening another branch collapses the currently expanded one.
 */
export function reduceObjectFlowgraphs(
  state: ObjectFlowgraphsState,
  action: ObjectFlowgraphsAction,
): ObjectFlowgraphsState {
  switch (action.type) {
    case 'toggle':
      return {
        expandedBranchKey:
          state.expandedBranchKey === action.flowgraphKey
            ? null
            : action.flowgraphKey,
      }
    case 'collapse':
      return { expandedBranchKey: null }
  }
}

/**
 * groupObjectUseBranches groups authorized ObjectUse entries by Flowgraph key
 * in deterministic order without exposing any restricted matches or counts.
 */
export function groupObjectUseBranches(
  uses: readonly ObjectUse[],
): ObjectFlowgraphBranch[] {
  const byGraph = new Map<string, ObjectFlowgraphBranch>()
  for (const use of uses) {
    const existing = byGraph.get(use.flowgraphKey)
    if (existing) {
      existing.nodes.push(use)
    } else {
      byGraph.set(use.flowgraphKey, {
        flowgraphKey: use.flowgraphKey,
        flowgraphName: use.flowgraphName,
        nodes: [use],
      })
    }
  }
  return [...byGraph.values()].toSorted((a, b) =>
    a.flowgraphKey.localeCompare(b.flowgraphKey),
  )
}
