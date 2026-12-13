import { useCallback, useMemo } from 'react'
import {
  LuActivity,
  LuCpu,
  LuFingerprint,
  LuHistory,
  LuPlay,
  LuSquare,
} from 'react-icons/lu'

import { useResourceValue } from '@aptre/bldr-sdk/hooks/useResource.js'
import { useStreamingResource } from '@aptre/bldr-sdk/hooks/useStreamingResource.js'
import { State as ExecutionState } from '@go/github.com/s4wave/spacewave/forge/execution/execution.pb.js'
import { Worker } from '@go/github.com/s4wave/spacewave/forge/worker/worker.pb.js'
import type { ProcessBindingInfo } from '@s4wave/sdk/space/space.pb.js'
import { SpaceContentsContext } from '@s4wave/web/contexts/resource-contexts.js'

import type { ObjectViewerComponentProps } from '@s4wave/web/object/object.js'
import { getObjectKey } from '@s4wave/web/object/object.js'
import { useObjectName } from '@s4wave/web/object/object-viewer-context.js'
import { useForgeBlock } from '@s4wave/web/forge/useForgeBlockData.js'
import { useForgeLinkedEntities } from '@s4wave/web/forge/useForgeLinkedEntities.js'
import {
  ForgeViewerShell,
  type ForgeViewerTab,
} from '@s4wave/web/forge/ForgeViewerShell.js'
import { forgeBlockStatus } from '@s4wave/web/forge/forge-block-status.js'
import { ForgeEntityLink } from '@s4wave/web/forge/ForgeEntityLink.js'
import { PRED_CLUSTER_TO_WORKER } from '@s4wave/web/forge/predicates.js'
import { StateBadge } from '@s4wave/web/forge/StateBadge.js'
import { InfoCard } from '@s4wave/web/ui/InfoCard.js'
import { FigureStrip } from '@s4wave/web/ui/FigureStrip.js'
import { FactList, FactRow } from '@s4wave/web/ui/FactList.js'
import {
  ViewerNotice,
  ViewerSectionHeading,
} from '@s4wave/web/object/ViewerNotice.js'
import { useForgeClusterSnapshot } from './useForgeClusterSnapshot.js'
import { WorkerTypeID } from '../../forge/worker/worker_typeid.pb.js'

// executionStateLabels words a run's state for its badge. StateBadge takes
// its tone from these words, so Complete keeps that stem.
const executionStateLabels: Record<number, string> = {
  [ExecutionState.ExecutionState_UNKNOWN]: 'Not started',
  [ExecutionState.ExecutionState_PENDING]: 'Waiting',
  [ExecutionState.ExecutionState_RUNNING]: 'Running',
  [ExecutionState.ExecutionState_COMPLETE]: 'Complete',
}

// RunTime is a run's local time, its exact ISO time on hover.
function RunTime({ at }: { at?: Date | null }) {
  if (!at) return <span>No time recorded</span>
  const iso = at.toISOString()
  return (
    <time dateTime={iso} title={iso}>
      {at.toLocaleString()}
    </time>
  )
}

// RunTarget names the Job and Task a run belongs to, its keys whole on hover.
function RunTarget({ jobKey, taskKey }: { jobKey: string; taskKey: string }) {
  const target = `${jobKey} / ${taskKey}`
  return (
    <div title={target} className="text-foreground-alt/50 truncate text-xs">
      {target}
    </div>
  )
}

// ForgeWorkerViewer displays a Forge Worker entity with tabbed layout.
export function ForgeWorkerViewer({
  objectInfo,
  worldState,
  objectState,
}: ObjectViewerComponentProps) {
  const objectKey = getObjectKey(objectInfo)
  const block = useForgeBlock(objectState, WorkerTypeID, Worker)
  const worker = block.value ?? undefined
  useObjectName(worker?.name)

  const { entities: clusters, loading: clustersLoading } =
    useForgeLinkedEntities(worldState, objectKey, PRED_CLUSTER_TO_WORKER, 'in')
  const { snapshot, loading: snapshotLoading } = useForgeClusterSnapshot(
    worldState,
    clusters.map((cluster) => cluster.objectKey),
  )
  const workerSnapshot = useMemo(
    () =>
      snapshot.workers.find(
        (workerSnapshot) => workerSnapshot.objectKey === objectKey,
      ) ?? null,
    [objectKey, snapshot.workers],
  )
  const peerIds = useMemo(() => workerSnapshot?.peerIds ?? [], [workerSnapshot])
  const peerIdSet = useMemo(() => new Set(peerIds), [peerIds])
  const executions = useMemo(
    () =>
      snapshot.executions.filter((execution) =>
        peerIdSet.has(execution.data.peerId ?? ''),
      ),
    [peerIdSet, snapshot.executions],
  )
  const activeExecutions = useMemo(
    () =>
      executions.filter(
        (execution) =>
          (execution.data.executionState ??
            ExecutionState.ExecutionState_UNKNOWN) !==
          ExecutionState.ExecutionState_COMPLETE,
      ),
    [executions],
  )
  const completeExecutions = useMemo(
    () =>
      executions.filter(
        (execution) =>
          (execution.data.executionState ??
            ExecutionState.ExecutionState_UNKNOWN) ===
          ExecutionState.ExecutionState_COMPLETE,
      ),
    [executions],
  )
  const contentsResource = SpaceContentsContext.useContext()
  const contents = useResourceValue(contentsResource)
  const contentsState = useStreamingResource(
    contentsResource,
    useCallback((contents, signal) => contents.watchState({}, signal), []),
    [],
  )
  const bindings = useMemo<ProcessBindingInfo[]>(
    () => contentsState.value?.processBindings ?? [],
    [contentsState.value?.processBindings],
  )
  const binding = useMemo(
    () => bindings.find((binding) => binding.objectKey === objectKey) ?? null,
    [bindings, objectKey],
  )
  const handleToggleWorker = useCallback(async () => {
    if (!contents) return
    await contents.setProcessBinding(
      objectKey,
      binding?.typeId ?? 'forge/worker',
      !(binding?.approved ?? false),
    )
  }, [binding?.approved, binding?.typeId, contents, objectKey])
  const approved = binding?.approved ?? false
  const actions = useMemo(() => {
    if (!binding && !contents) return []
    return [
      {
        label: approved ? 'Stop Worker' : 'Start Worker',
        icon: approved ? (
          <LuSquare className="size-3.5" />
        ) : (
          <LuPlay className="size-3.5" />
        ),
        onClick: () => {
          void handleToggleWorker()
        },
      },
    ]
  }, [approved, binding, contents, handleToggleWorker])

  const tabs: ForgeViewerTab[] = useMemo(
    () => [
      {
        id: 'overview',
        label: 'Overview',
        content: (
          <div className="space-y-3">
            {binding && (
              <ViewerNotice
                testId="forge-worker-approval"
                role="status"
                tone={approved ? 'neutral' : 'warning'}
                icon={approved ? <LuPlay /> : undefined}
              >
                {approved
                  ? 'This Worker may run Forge tasks on this device.'
                  : 'This Worker is stopped on this device. Start Worker lets it run Forge tasks here.'}
              </ViewerNotice>
            )}
            <FigureStrip
              figures={[
                {
                  label: 'Clusters',
                  value: clustersLoading ? '-' : clusters.length,
                },
                {
                  label: 'Running now',
                  value: activeExecutions.length,
                  unit: `of ${Math.max(peerIds.length, 1)}`,
                  detail: 'one per identity',
                },
              ]}
            />
            <InfoCard>
              <ViewerSectionHeading
                icon={<LuFingerprint />}
                count={snapshotLoading ? undefined : peerIds.length}
                ruled={false}
                inset="none"
              >
                Identities
              </ViewerSectionHeading>
              {snapshotLoading && (
                <div className="text-foreground-alt/50 text-xs">
                  Loading this Worker's identities…
                </div>
              )}
              {!snapshotLoading && peerIds.length === 0 && (
                <div className="text-foreground-alt/50 text-xs">
                  No identity linked to this Worker yet.
                </div>
              )}
              {!snapshotLoading && peerIds.length > 0 && (
                <FactList>
                  {peerIds.map((peerId) => (
                    <FactRow key={peerId} label="Peer ID" value={peerId} />
                  ))}
                </FactList>
              )}
            </InfoCard>
          </div>
        ),
      },
      {
        id: 'assignments',
        label: 'Running',
        content: (
          <div className="space-y-2">
            <ViewerSectionHeading
              icon={<LuActivity />}
              count={activeExecutions.length}
              ruled={false}
              inset="none"
            >
              Running now
            </ViewerSectionHeading>
            {activeExecutions.length === 0 && (
              <div className="border-foreground/6 bg-background-card/30 rounded-lg border p-3.5">
                <div className="text-foreground-alt/40 flex items-center gap-2 p-1 text-xs">
                  <LuActivity className="size-3.5 shrink-0" />
                  <span>Nothing is running on this Worker right now.</span>
                </div>
              </div>
            )}
            {activeExecutions.map((execution) => (
              <div
                key={execution.objectKey}
                className="border-foreground/6 bg-background-card/30 hover:border-foreground/12 hover:bg-background-card/50 space-y-2 rounded-lg border px-3.5 py-2.5 transition duration-150"
              >
                <div className="flex flex-wrap items-center justify-between gap-x-3 gap-y-1">
                  <div className="min-w-0 flex-1 basis-40">
                    <ForgeEntityLink
                      objectKey={execution.objectKey}
                      className="text-foreground truncate text-sm font-medium"
                    />
                    <RunTarget
                      jobKey={execution.jobKey}
                      taskKey={execution.taskKey}
                    />
                  </div>
                  <StateBadge
                    state={execution.data.executionState ?? 0}
                    labels={executionStateLabels}
                  />
                </div>
                <div className="text-foreground-alt/50 flex flex-wrap gap-x-3 gap-y-1 text-xs">
                  <span>
                    Created <RunTime at={execution.data.timestamp} />
                  </span>
                </div>
              </div>
            ))}
          </div>
        ),
      },
      {
        id: 'history',
        label: 'History',
        content: (
          <div className="space-y-2">
            <ViewerSectionHeading
              icon={<LuHistory />}
              count={completeExecutions.length}
              ruled={false}
              inset="none"
            >
              Finished runs
            </ViewerSectionHeading>
            {completeExecutions.length === 0 && (
              <div className="border-foreground/6 bg-background-card/30 rounded-lg border p-3.5">
                <div className="text-foreground-alt/40 flex items-center gap-2 p-1 text-xs">
                  <LuHistory className="size-3.5 shrink-0" />
                  <span>No finished runs yet.</span>
                </div>
              </div>
            )}
            {completeExecutions.map((execution) => (
              <div
                key={execution.objectKey}
                className="border-foreground/6 bg-background-card/30 hover:border-foreground/12 hover:bg-background-card/50 space-y-2 rounded-lg border px-3.5 py-2.5 transition duration-150"
              >
                <div className="flex flex-wrap items-center justify-between gap-x-3 gap-y-1">
                  <div className="min-w-0 flex-1 basis-40">
                    <ForgeEntityLink
                      objectKey={execution.objectKey}
                      className="text-foreground truncate text-sm font-medium"
                    />
                    <RunTarget
                      jobKey={execution.jobKey}
                      taskKey={execution.taskKey}
                    />
                  </div>
                  <StateBadge
                    state={execution.data.executionState ?? 0}
                    labels={executionStateLabels}
                  />
                </div>
                <div className="text-foreground-alt/50 flex flex-wrap gap-x-3 gap-y-1 text-xs">
                  <span>
                    {(execution.data.result?.success ?? false)
                      ? 'Succeeded'
                      : 'Did not succeed'}
                  </span>
                  <span>
                    Created <RunTime at={execution.data.timestamp} />
                  </span>
                </div>
              </div>
            ))}
          </div>
        ),
      },
    ],
    [
      activeExecutions,
      approved,
      binding,
      clusters,
      clustersLoading,
      completeExecutions,
      peerIds,
      snapshotLoading,
    ],
  )

  // Details lists the worker's identity behind the bar.
  const facts = (
    <>
      {worker?.name && <FactRow kind="text" label="Name" value={worker.name} />}
      <FactRow label="Object Key" value={objectKey} />
    </>
  )

  return (
    <ForgeViewerShell
      stateKey={objectKey}
      icon={<LuCpu className="size-4" />}
      title={worker?.name || 'Worker'}
      details={{ label: 'Worker', facts }}
      status={forgeBlockStatus('the worker', block)}
      tabs={tabs}
      actions={actions}
    />
  )
}
