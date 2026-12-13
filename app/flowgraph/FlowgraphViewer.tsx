import { useCallback, useMemo, type ReactNode } from 'react'
import { LuCheck, LuGitBranch, LuTriangleAlert } from 'react-icons/lu'

import { useStreamingResource } from '@aptre/bldr-sdk/hooks/useStreamingResource.js'
import { SpaceContainerContext } from '@s4wave/web/contexts/space-container-context.js'
import { useAccessTypedHandle } from '@s4wave/web/hooks/useAccessTypedHandle.js'
import type { ObjectViewerComponentProps } from '@s4wave/web/object/object.js'
import { getObjectKey } from '@s4wave/web/object/object.js'
import { ViewerBar } from '@s4wave/web/object/ViewerBar.js'
import { ViewerSide } from '@s4wave/web/object/ViewerSide.js'
import { ViewerStatus } from '@s4wave/web/object/ViewerStatus.js'
import {
  resourceStatus,
  type ViewerStatusProps,
} from '@s4wave/web/object/viewer-status.js'
import { FactRow } from '@s4wave/web/ui/FactList.js'
import type {
  FlowgraphNode,
  FlowgraphSnapshot,
  FlowgraphTrial,
} from '@s4wave/sdk/flowgraph/flowgraph.pb.js'
import { FlowgraphTypeID } from '@s4wave/sdk/flowgraph/flowgraph_typeid.pb.js'
import { FlowgraphHandle } from '@s4wave/sdk/flowgraph/flowgraph.js'

import { FlowgraphCanvas } from './FlowgraphCanvas.js'
import { buildGraph, nodeStep, type FlowgraphGraph } from './flowgraphGraph.js'
import {
  useFlowgraphEditor,
  type FlowgraphEditor,
} from './useFlowgraphEditor.js'

/**
 * FlowgraphViewer renders a live Spacewave Flowgraph as a node graph: the
 * canvas fills the viewer, the side column summarizes the revision, and a
 * pending trial shows a banner with Confirm trial.
 */
export function FlowgraphViewer({
  objectInfo,
  worldState,
}: ObjectViewerComponentProps) {
  const flowgraphKey = getObjectKey(objectInfo)
  const { navigateToObjects } = SpaceContainerContext.useContext()
  const handle = useAccessTypedHandle(
    worldState,
    flowgraphKey,
    FlowgraphHandle,
    FlowgraphTypeID,
  )

  // Watch the Flowgraph and derive its graph once per snapshot.
  const streamFactory = useCallback(
    (h: FlowgraphHandle, signal: AbortSignal) => h.watch(signal),
    [],
  )
  const snapshotResource = useStreamingResource(handle, streamFactory, [])
  const snapshot = snapshotResource.value
  const graph = useMemo(
    () => (snapshot ? buildGraph(snapshot) : null),
    [snapshot],
  )
  const editor = useFlowgraphEditor(handle.value)

  const status = flowgraphStatus(snapshot, snapshotResource)
  return (
    <FlowgraphViewerBody
      flowgraphKey={flowgraphKey}
      snapshot={snapshot ?? null}
      graph={graph}
      status={status}
      editor={editor}
      onNavigate={navigateToObjects}
    />
  )
}

// FlowgraphViewerBodyProps configures FlowgraphViewerBody.
export interface FlowgraphViewerBodyProps {
  flowgraphKey: string
  snapshot: FlowgraphSnapshot | null
  graph: FlowgraphGraph | null
  // status is the loading or failure state shown before a snapshot.
  status: ViewerStatusProps | null
  editor: FlowgraphEditor
  onNavigate: (keys: string[]) => void
}

/**
 * FlowgraphViewerBody renders the viewer from a snapshot and an editor, so
 * fixture pages can show every state without a Flowgraph resource.
 */
export function FlowgraphViewerBody({
  flowgraphKey,
  snapshot,
  graph,
  status,
  editor,
  onNavigate,
}: FlowgraphViewerBodyProps) {
  const pendingTrial = activePendingTrial(snapshot)
  const facts: ReactNode = snapshot ? (
    <FlowgraphFacts snapshot={snapshot} />
  ) : null

  return (
    <div className="bg-background-primary flex h-full w-full flex-col">
      <ViewerBar
        icon={<LuGitBranch />}
        title={snapshot?.state?.name || flowgraphKey || 'Flowgraph'}
        description={
          snapshot ? `rev ${(snapshot.revision ?? 0n).toString()}` : undefined
        }
        details={
          facts ? { label: 'Flowgraph', facts, narrow: true } : undefined
        }
        actions={
          pendingTrial
            ? [
                {
                  id: 'confirm-trial',
                  label: 'Confirm trial',
                  icon: <LuCheck />,
                  onClick: () => void editor.confirmTrial(pendingTrial),
                },
              ]
            : []
        }
      />
      {pendingTrial ? (
        <TrialBanner
          trial={pendingTrial}
          busy={editor.busy}
          onConfirm={editor.confirmTrial}
        />
      ) : null}
      {status ? <ViewerStatus {...status} /> : null}
      {graph ? (
        <ViewerSide label="Flowgraph" facts={facts}>
          <FlowgraphCanvas
            graph={graph}
            editor={editor}
            onNavigate={onNavigate}
          />
        </ViewerSide>
      ) : null}
    </div>
  )
}

// flowgraphStatus is the loading or failure state shown before a snapshot.
function flowgraphStatus(
  snapshot: FlowgraphSnapshot | null | undefined,
  snapshotResource: Parameters<typeof resourceStatus>[1],
): ViewerStatusProps | null {
  if (snapshot) return null
  return (
    resourceStatus('the Flowgraph', snapshotResource) ?? {
      state: 'failed' as const,
      message: 'The Flowgraph returned no snapshot.',
      retry: snapshotResource.retry,
    }
  )
}

// activePendingTrial returns the trial awaiting confirmation, if any.
function activePendingTrial(
  snapshot: FlowgraphSnapshot | null | undefined,
): FlowgraphTrial | null {
  const trial = snapshot?.state?.trial
  return trial && trial.trialId && !trial.confirmed ? trial : null
}

// TrialBanner says a trial revision is running and offers to confirm it.
function TrialBanner({
  trial,
  busy,
  onConfirm,
}: {
  trial: FlowgraphTrial
  busy: boolean
  onConfirm: (trial: FlowgraphTrial) => Promise<void>
}) {
  return (
    <div
      role="status"
      className="border-foreground/8 bg-warning/10 text-warning viewer-inset-x flex shrink-0 items-center justify-between gap-2 border-b py-1.5 text-xs"
    >
      <span className="flex items-center gap-1.5">
        <LuTriangleAlert aria-hidden className="size-3.5 shrink-0" />
        <span>
          Trial {trial.trialId} pending. Rolls back to rev{' '}
          {(trial.acceptedRevision ?? 0n).toString()} unless confirmed.
        </span>
      </span>
      <button
        type="button"
        disabled={busy}
        onClick={() => void onConfirm(trial)}
        className="focus-ring border-warning/40 hover:bg-warning/20 h-6 rounded border px-2 font-medium transition-colors disabled:opacity-50"
      >
        Confirm trial
      </button>
    </div>
  )
}

// FlowgraphFacts summarizes the revision, node counts, cables and trial.
function FlowgraphFacts({ snapshot }: { snapshot: FlowgraphSnapshot }) {
  const nodes = snapshot.state?.nodes ?? {}
  const cableCount = Object.keys(snapshot.state?.connections ?? {}).length
  const { standingCount, stepCount } = countNodes(nodes)
  const trial = snapshot.state?.trial
  const trialLabel =
    trial && trial.trialId
      ? `${trial.trialId} (${trial.confirmed ? 'confirmed' : 'pending'})`
      : 'None'
  const row = (label: string, value: string) => (
    <FactRow label={label} value={value} kind="text" control={null} />
  )
  return (
    <>
      {row('Revision', (snapshot.revision ?? 0n).toString())}
      {row('Standing', String(standingCount))}
      {row('Steps', String(stepCount))}
      {row('Cables', String(cableCount))}
      {row('Trial', trialLabel)}
    </>
  )
}

// countNodes splits the nodes into Steps and standing nodes.
function countNodes(nodes: Record<string, FlowgraphNode>) {
  let standingCount = 0
  let stepCount = 0
  for (const node of Object.values(nodes)) {
    if (nodeStep(node)) stepCount++
    else standingCount++
  }
  return { standingCount, stepCount }
}
