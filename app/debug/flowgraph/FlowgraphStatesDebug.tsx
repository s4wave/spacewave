import { useMemo, useState } from 'react'

import { useParams } from '@s4wave/web/router/router-context.js'

import { FlowgraphViewerBody } from '@s4wave/app/flowgraph/FlowgraphViewer.js'
import { buildGraph } from '@s4wave/app/flowgraph/flowgraphGraph.js'
import type { FlowgraphEditor } from '@s4wave/app/flowgraph/useFlowgraphEditor.js'
import type { FlowgraphRunsView } from '@s4wave/app/flowgraph/FlowgraphViewer.js'
import { pickedRunKey } from '@s4wave/app/flowgraph/flowgraphRuns.js'

import { FLOWGRAPH_STATES, noop } from './fixtures.js'

// fixtureEditor accepts every write and changes nothing, so presses on the
// fixture page are safe.
const fixtureEditor: FlowgraphEditor = {
  busy: false,
  connect: async () => {},
  disconnect: async () => {},
  removeNode: async () => {},
  confirmTrial: async () => {},
  cancelRun: async () => {},
  resumeRun: async () => {},
}

/**
 * FlowgraphStatesView renders the Flowgraph viewer in one named state with
 * demonstration data, so each state can be captured and linted.
 */
export function FlowgraphStatesView({ state }: { state: string }) {
  const fixture = useMemo(
    () => (FLOWGRAPH_STATES[state] ?? FLOWGRAPH_STATES.loaded)(),
    [state],
  )
  const graph = useMemo(
    () => (fixture.snapshot ? buildGraph(fixture.snapshot) : null),
    [fixture],
  )

  // Run presses change the pick, so the page shows each run it lists.
  const [pick, setPick] = useState(fixture.runs.pick)
  const runKey = pickedRunKey(pick, fixture.runs.list?.runs)
  const runs: FlowgraphRunsView = {
    list: fixture.runs.list,
    error: fixture.runs.error,
    retry: noop,
    pick,
    onPick: setPick,
    run: runKey ? (fixture.runs.runs[runKey] ?? null) : null,
    runError: fixture.runs.runError,
    runRetry: noop,
  }
  return (
    <FlowgraphViewerBody
      flowgraphKey="doc-pipeline"
      snapshot={fixture.snapshot}
      graph={graph}
      status={fixture.status}
      editor={fixtureEditor}
      runs={runs}
      onNavigate={noop}
    />
  )
}

// FlowgraphStatesDebug is the /debug/ui/flowgraph/:state route.
export function FlowgraphStatesDebug() {
  const params = useParams()
  const state = params?.state ?? 'loaded'
  return <FlowgraphStatesView key={state} state={state} />
}
