import { useMemo } from 'react'

import { useParams } from '@s4wave/web/router/router-context.js'

import { FlowgraphViewerBody } from '@s4wave/app/flowgraph/FlowgraphViewer.js'
import { buildGraph } from '@s4wave/app/flowgraph/flowgraphGraph.js'
import type { FlowgraphEditor } from '@s4wave/app/flowgraph/useFlowgraphEditor.js'

import { FLOWGRAPH_STATES, noop } from './fixtures.js'

// fixtureEditor accepts every write and changes nothing, so presses on the
// fixture page are safe.
const fixtureEditor: FlowgraphEditor = {
  busy: false,
  connect: async () => {},
  disconnect: async () => {},
  removeNode: async () => {},
  confirmTrial: async () => {},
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
  return (
    <FlowgraphViewerBody
      flowgraphKey="doc-pipeline"
      snapshot={fixture.snapshot}
      graph={graph}
      status={fixture.status}
      editor={fixtureEditor}
      onNavigate={noop}
    />
  )
}

// FlowgraphStatesDebug is the /debug/ui/flowgraph/:state route.
export function FlowgraphStatesDebug() {
  const params = useParams()
  return <FlowgraphStatesView state={params?.state ?? 'loaded'} />
}
