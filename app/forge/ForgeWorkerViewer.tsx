import { useCallback, useMemo, type ReactNode } from 'react'
import { LuActivity, LuCpu, LuHistory, LuPlay, LuSquare } from 'react-icons/lu'

import { useResourceValue } from '@aptre/bldr-sdk/hooks/useResource.js'
import { useStreamingResource } from '@aptre/bldr-sdk/hooks/useStreamingResource.js'
import { Worker } from '@go/github.com/s4wave/spacewave/forge/worker/worker.pb.js'
import type { ProcessBindingInfo } from '@s4wave/sdk/space/space.pb.js'
import { SpaceContentsContext } from '@s4wave/web/contexts/resource-contexts.js'

import type { ObjectViewerComponentProps } from '@s4wave/web/object/object.js'
import { getObjectKey } from '@s4wave/web/object/object.js'
import { useObjectName } from '@s4wave/web/object/object-viewer-context.js'
import { useForgeBlock } from '@s4wave/web/forge/useForgeBlockData.js'
import { useForgeLinkedEntities } from '@s4wave/web/forge/useForgeLinkedEntities.js'
import { ForgeViewerShell } from '@s4wave/web/forge/ForgeViewerShell.js'
import { forgeBlockStatus } from '@s4wave/web/forge/forge-block-status.js'
import { PRED_CLUSTER_TO_WORKER } from '@s4wave/web/forge/predicates.js'
import { StateBadge } from '@s4wave/web/forge/StateBadge.js'
import { FactRow } from '@s4wave/web/ui/FactList.js'
import {
  ViewerNotice,
  ViewerSectionHeading,
} from '@s4wave/web/object/ViewerNotice.js'
import { ForgeList, ForgeQuiet, OpenPress } from './ForgeRow.js'
import { forgeKeyName } from './forge-format.js'
import { ForgeRunRow } from './ForgeRunRow.js'
import { compareRuns } from './forge-runs.js'
import { forgeIsComplete } from './forge-status.js'
import {
  useForgeClusterSnapshot,
  type ForgeClusterExecutionSnapshot,
} from './useForgeClusterSnapshot.js'
import { WorkerTypeID } from '../../forge/worker/worker_typeid.pb.js'

// useWorkerBinding reads whether this device runs the Worker, and the press
// that starts or stops it here.
function useWorkerBinding(objectKey: string) {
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
        icon: approved ? <LuSquare /> : <LuPlay />,
        variant: approved ? undefined : ('primary' as const),
        onClick: () => {
          void handleToggleWorker()
        },
      },
    ]
  }, [approved, binding, contents, handleToggleWorker])
  return { binding, approved, actions }
}

// runsDescription words the Worker's load for the bar.
function runsDescription(running: number, finished: number): string {
  if (running) return `${running} running, ${finished} finished`
  if (finished) return `Idle, ${finished} finished`
  return 'Idle'
}

// WorkerFacts are the Worker's facts: whether it runs on this device, its
// Cluster, the identities it runs as and its key. clusters is null while
// they load.
function WorkerFacts({
  objectKey,
  binding,
  clusters,
  peerIds,
}: {
  objectKey: string
  binding: ProcessBindingInfo | null
  clusters: { objectKey: string }[] | null
  peerIds: string[]
}) {
  const only = clusters?.length === 1 ? clusters[0].objectKey : undefined
  return (
    <>
      {binding && (
        <FactRow
          kind="text"
          label="This device"
          value={binding.approved ? 'Started' : 'Stopped'}
          control={null}
        />
      )}
      {clusters && (
        <FactRow
          kind="text"
          label={only ? 'Cluster' : 'Clusters'}
          value={only ? forgeKeyName(only, 'Cluster') : String(clusters.length)}
          control={only ? <OpenPress objectKey={only} label="cluster" /> : null}
        />
      )}
      {peerIds.map((peerId) => (
        <FactRow key={peerId} label="Identity" value={peerId} />
      ))}
      <FactRow label="Object key" value={objectKey} />
    </>
  )
}

// RunSection is one headed list of the Worker's runs. first drops the rule
// above the first section.
function RunSection({
  label,
  icon,
  runs,
  loading,
  empty,
  taskNames,
  first,
}: {
  label: string
  icon: ReactNode
  runs: ForgeClusterExecutionSnapshot[]
  loading: boolean
  empty: string
  taskNames: Map<string, string>
  first?: boolean
}) {
  return (
    <section aria-label={label}>
      <ViewerSectionHeading
        icon={icon}
        count={loading ? undefined : runs.length}
        ruled={!first}
      >
        {label}
      </ViewerSectionHeading>
      {runs.length === 0 ? (
        <ForgeQuiet>{loading ? 'Loading runs' : empty}</ForgeQuiet>
      ) : (
        <ForgeList label={label}>
          {runs.map((run) => (
            <ForgeRunRow
              key={run.objectKey}
              run={run}
              taskName={taskNames.get(run.taskKey)}
            />
          ))}
        </ForgeList>
      )}
    </section>
  )
}

/**
 * ForgeWorkerViewer shows a Forge Worker: whether it may run on this
 * device, what it runs now and what it ran. The facts list its Clusters and
 * the identities it runs as.
 */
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
    () => snapshot.workers.find((w) => w.objectKey === objectKey) ?? null,
    [objectKey, snapshot.workers],
  )
  const peerIds = useMemo(() => workerSnapshot?.peerIds ?? [], [workerSnapshot])
  const taskNames = useMemo(
    () => new Map(snapshot.tasks.map((t) => [t.objectKey, t.data.name ?? ''])),
    [snapshot.tasks],
  )
  const { running, finished } = useMemo(() => {
    const peers = new Set(peerIds)
    const mine = snapshot.executions
      .filter((e) => peers.has(e.data.peerId ?? ''))
      .toSorted(compareRuns)
    return {
      running: mine.filter(
        (e) => !forgeIsComplete('execution', e.data.executionState),
      ),
      finished: mine.filter((e) =>
        forgeIsComplete('execution', e.data.executionState),
      ),
    }
  }, [peerIds, snapshot.executions])

  const { binding, approved, actions } = useWorkerBinding(objectKey)
  const loading = clustersLoading || snapshotLoading

  return (
    <ForgeViewerShell
      stateKey={objectKey}
      icon={<LuCpu className="size-4" />}
      title={worker?.name || forgeKeyName(objectKey, 'Worker')}
      badge={
        binding ? (
          <StateBadge
            state={0}
            labels={{ 0: approved ? 'Started' : 'Stopped' }}
          />
        ) : undefined
      }
      description={
        loading ? undefined : runsDescription(running.length, finished.length)
      }
      notices={
        binding && !approved ? (
          <ViewerNotice
            testId="forge-worker-approval"
            role="status"
            tone="warning"
          >
            This Worker is stopped on this device. Start Worker lets it run
            Forge tasks here.
          </ViewerNotice>
        ) : null
      }
      side={{
        label: 'Worker',
        facts: (
          <WorkerFacts
            objectKey={objectKey}
            binding={binding}
            clusters={clustersLoading ? null : clusters}
            peerIds={peerIds}
          />
        ),
      }}
      status={forgeBlockStatus('the worker', block)}
      actions={actions}
    >
      <RunSection
        label="Running now"
        icon={<LuActivity />}
        runs={running}
        loading={loading}
        empty="Nothing is running on this Worker."
        taskNames={taskNames}
        first
      />
      <RunSection
        label="Finished"
        icon={<LuHistory />}
        runs={finished}
        loading={loading}
        empty="No finished runs yet."
        taskNames={taskNames}
      />
    </ForgeViewerShell>
  )
}
