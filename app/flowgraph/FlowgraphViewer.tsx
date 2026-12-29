import { useCallback, useMemo } from 'react'
import { LuCheck, LuGitBranch, LuTriangleAlert } from 'react-icons/lu'

import type { Resource } from '@aptre/bldr-sdk/hooks/useResource.js'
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
import type { ReopenedEvidence } from '@s4wave/sdk/flowgraph/evidence.js'
import type { BrokenConnectionRecord } from '@s4wave/sdk/flowgraph/ownership.js'
import type { AttemptArtifact } from '@s4wave/sdk/flowgraph/script.js'
import type {
  FlowgraphRun,
  FlowgraphRunList,
  FlowgraphSnapshot,
  FlowgraphTrial,
} from '@s4wave/sdk/flowgraph/flowgraph.pb.js'
import { FlowgraphTypeID } from '@s4wave/sdk/flowgraph/flowgraph_typeid.pb.js'
import { FlowgraphHandle } from '@s4wave/sdk/flowgraph/flowgraph.js'
import type { IWorldState } from '@s4wave/sdk/world/world-state.js'

import { usePath } from '@s4wave/web/router/router-context.js'

import type { CableValues } from './FlowgraphCableValue.js'
import { FlowgraphCanvas } from './FlowgraphCanvas.js'
import {
  FlowgraphRunRows as RunList,
  FlowgraphRunRail,
  FlowgraphRunStrip,
} from './FlowgraphRunViews.js'
import { buildGraph, type FlowgraphGraph } from './flowgraphGraph.js'
import {
  parseFlowgraphPath,
  targetNode,
  targetPort,
  type FlowgraphTarget,
} from './flowgraphPath.js'
import {
  nodeRuns,
  pickedRunKey,
  summarizeRun,
  togglePick,
  type RunPick,
} from './flowgraphRuns.js'
import {
  useFlowgraphEditor,
  type FlowgraphEditor,
} from './useFlowgraphEditor.js'
import { useFlowgraphRuns } from './useFlowgraphRuns.js'

/**
 * FlowgraphViewer is the Flowgraph workbench: the canvas fills the viewer,
 * the side column lists the graph's runs, the shown run heads the canvas and
 * marks each node's part in it, and a pending trial shows a banner with
 * Confirm trial. A link may open it at a node or a run.
 */
export function FlowgraphViewer(props: ObjectViewerComponentProps) {
  const path = usePath()
  return (
    <FlowgraphViewerAt
      key={path}
      target={parseFlowgraphPath(path)}
      {...props}
    />
  )
}

// FlowgraphViewerAt is the workbench opened at one target.
function FlowgraphViewerAt({
  target,
  objectInfo,
  worldState,
}: ObjectViewerComponentProps & { target: FlowgraphTarget }) {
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
  const editor = useFlowgraphEditor(handle.value, snapshot?.revision ?? 0n)
  const runs = useFlowgraphRuns(
    handle,
    target.kind === 'run'
      ? { kind: 'run', runKey: target.runKey }
      : { kind: 'latest' },
  )

  const status = flowgraphStatus(snapshot, snapshotResource)
  return (
    <FlowgraphViewerBody
      flowgraphKey={flowgraphKey}
      snapshot={snapshot ?? null}
      graph={graph}
      status={status}
      editor={editor}
      runs={runs}
      world={worldState}
      target={target}
      onNavigate={navigateToObjects}
    />
  )
}

// FlowgraphRunsView is the graph's run list and the run the canvas shows.
export interface FlowgraphRunsView {
  // values follows the graph's cables, or null before the graph opens.
  values: CableValues | null
  // list is the newest runs, or null before the first read.
  list: FlowgraphRunList | null
  // error is the list watch's failure.
  error: string | null
  retry: () => void
  pick: RunPick
  onPick: (pick: RunPick) => void
  // run is the shown run's stored state, or null while it loads.
  run: FlowgraphRun | null
  // runError is the shown run watch's failure.
  runError: string | null
  runRetry: () => void
}

// FlowgraphViewerBodyProps configures FlowgraphViewerBody.
export interface FlowgraphViewerBodyProps {
  flowgraphKey: string
  snapshot: FlowgraphSnapshot | null
  graph: FlowgraphGraph | null
  // status is the loading or failure state shown before a snapshot.
  status: ViewerStatusProps | null
  editor: FlowgraphEditor
  runs: FlowgraphRunsView
  world: Resource<IWorldState>
  // target is what a link into the graph shows first.
  target: FlowgraphTarget
  onNavigate: (keys: string[]) => void
  brokenConnections?: readonly BrokenConnectionRecord[]
  reopenedEvidence?: ReopenedEvidence | null
  attemptArtifacts?:
    | ReadonlyMap<string, AttemptArtifact>
    | Record<string, AttemptArtifact>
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
  runs,
  world,
  target,
  onNavigate,
  brokenConnections,
  reopenedEvidence,
  attemptArtifacts,
}: FlowgraphViewerBodyProps) {
  const pendingTrial = activePendingTrial(snapshot)

  // Resolve the shown run and each node's part in it.
  const shownKey = pickedRunKey(runs.pick, runs.list?.runs)
  const shownRun = shownKey ? runs.run : null
  const shownNodes = useMemo(
    () => (shownRun ? nodeRuns(shownRun) : null),
    [shownRun],
  )
  const summary = resolveShownRunSummary(shownKey, shownRun, runs.list)
  const runList = (
    <RunList
      list={runs.list}
      error={runs.error}
      retry={runs.retry}
      shownKey={shownKey}
      onPress={(key) =>
        runs.onPick(togglePick(runs.pick, runs.list?.runs, key))
      }
    />
  )

  return (
    <div className="bg-background-primary flex h-full w-full flex-col">
      <ViewerBar
        icon={<LuGitBranch />}
        title={flowgraphBarTitle(snapshot, flowgraphKey)}
        description={snapshot ? graphSummary(snapshot) : undefined}
        details={{ label: 'Runs', facts: runList, narrow: true }}
        actions={trialBarActions(pendingTrial, editor)}
      />
      <StaleConflictBanner
        conflict={editor.staleConflict ?? null}
        onDismiss={editor.dismissStaleConflict}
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
        <ViewerSide
          label="Runs"
          facts={runList}
          rail={<FlowgraphRunRail list={runs.list} />}
        >
          {shownKey ? (
            <FlowgraphRunStrip
              runKey={shownKey}
              summary={summary}
              error={runs.runError}
              retry={runs.runRetry}
              revision={snapshot?.revision ?? 0n}
              busy={editor.busy}
              onCancel={(key) => void editor.cancelRun(key)}
              onResume={(key) => void editor.resumeRun(key)}
              onHide={() => runs.onPick({ kind: 'none' })}
            />
          ) : null}
          <FlowgraphCanvas
            graph={graph}
            revision={snapshot?.revision ?? 0n}
            world={world}
            editor={editor}
            runKey={shownKey}
            values={runs.values}
            focusNodeId={targetNode(target, shownRun)}
            focusPort={targetPort(target)}
            nodeRuns={shownNodes}
            onNavigate={onNavigate}
            flowgraphKey={flowgraphKey}
            snapshot={snapshot}
            brokenConnections={brokenConnections}
            shownRun={shownRun}
            reopenedEvidence={reopenedEvidence}
            attemptArtifacts={attemptArtifacts}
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

// graphSummary is the bar's line under the title, such as "rev 2, 6 nodes,
// 5 cables".
function graphSummary(snapshot: FlowgraphSnapshot): string {
  const nodes = Object.keys(snapshot.state?.nodes ?? {}).length
  const cables = Object.keys(snapshot.state?.connections ?? {}).length
  const plural = (n: number, one: string) => `${n} ${one}${n === 1 ? '' : 's'}`
  return [
    `rev ${(snapshot.revision ?? 0n).toString()}`,
    plural(nodes, 'node'),
    plural(cables, 'cable'),
  ].join(', ')
}

// StaleConflictBanner reports an optimistic-concurrency edit rejection.
function StaleConflictBanner({
  conflict,
  onDismiss,
}: {
  conflict: NonNullable<FlowgraphEditor['staleConflict']> | null
  onDismiss?: () => void
}) {
  if (!conflict) return null
  return (
    <div
      role="alert"
      className="bg-warning/10 border-warning/30 viewer-inset-x flex shrink-0 items-center justify-between gap-2 border-b py-1.5 text-xs"
    >
      <span className="text-warning">
        Stale edit rejected: expected rev {conflict.expectedRevision.toString()}
        , current graph is at rev {conflict.currentRevision.toString()}.
      </span>
      {onDismiss ? (
        <button
          type="button"
          onClick={onDismiss}
          className="focus-ring text-foreground-alt hover:text-foreground rounded px-2 py-0.5 font-medium"
        >
          Dismiss
        </button>
      ) : null}
    </div>
  )
}

// flowgraphBarTitle chooses the viewer bar heading from snapshot or key.
function flowgraphBarTitle(
  snapshot: FlowgraphSnapshot | null,
  flowgraphKey: string,
): string {
  return snapshot?.state?.name || flowgraphKey || 'Flowgraph'
}

// resolveShownRunSummary derives the run strip summary from live state or list row.
function resolveShownRunSummary(
  shownKey: string | null,
  shownRun: FlowgraphRun | null,
  list: FlowgraphRunList | null,
) {
  if (shownKey && shownRun) return summarizeRun(shownKey, shownRun)
  return list?.runs?.find((r) => r.runKey === shownKey) ?? null
}

// trialBarActions returns the ViewerBar confirm action when a trial is pending.
function trialBarActions(
  pendingTrial: FlowgraphTrial | null,
  editor: FlowgraphEditor,
) {
  if (!pendingTrial) return []
  return [
    {
      id: 'confirm-trial',
      label: 'Confirm trial',
      icon: <LuCheck />,
      onClick: () => void editor.confirmTrial(pendingTrial),
    },
  ]
}
