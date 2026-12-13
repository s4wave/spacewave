/* eslint-disable react-doctor/no-giant-component */
import { useCallback, useMemo, useState } from 'react'
import { LuServer, LuCpu, LuBriefcase, LuPlay, LuPlus } from 'react-icons/lu'

import {
  Cluster,
  ClusterStartJobOp,
} from '@go/github.com/s4wave/spacewave/forge/cluster/cluster.pb.js'
import { State as JobState } from '@go/github.com/s4wave/spacewave/forge/job/job.pb.js'
import { State as TaskState } from '@go/github.com/s4wave/spacewave/forge/task/task.pb.js'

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
import {
  PRED_CLUSTER_TO_JOB,
  PRED_CLUSTER_TO_WORKER,
} from '@s4wave/web/forge/predicates.js'
import { FactRow } from '@s4wave/web/ui/FactList.js'
import type { ViewerBarAction } from '@s4wave/web/object/ViewerBar.js'
import { SpaceContainerContext } from '@s4wave/web/contexts/space-container-context.js'
import { toast } from '@s4wave/web/ui/toast.js'
import { CreateWizardObjectOp } from '@s4wave/sdk/world/wizard/wizard.pb.js'
import { ForgeJobCreateOp } from '@s4wave/core/forge/job/job.pb.js'
import { buildWizardObjectKey } from '@s4wave/app/space/create-op-builders.js'
import { ViewerNotice } from '@s4wave/web/object/ViewerNotice.js'
import {
  ForgeList,
  ForgeQuiet,
  ForgeRow,
  ForgeStatusBadge,
  ForgeTime,
  RowPress,
} from './ForgeRow.js'
import { forgeKeyName, useForgeOpen } from './forge-format.js'
import {
  describeResult,
  forgeIsComplete,
  forgeOutcome,
  forgeStatusLabel,
} from './forge-status.js'
import {
  useForgeClusterSnapshot,
  type ForgeClusterJobSnapshot,
  type ForgeClusterSnapshot,
  type ForgeClusterTaskSnapshot,
  type ForgeClusterWorkerSnapshot,
} from './useForgeClusterSnapshot.js'
import { useVisibleObjectWizardTypeSet } from '../space/useVisibleObjectWizardTypeSet.js'
import { CreateWizardObjectOpTypeID } from '@s4wave/sdk/world/wizard/wizard_typeid.pb.js'
import { ClusterTypeID } from '../../forge/cluster/cluster_typeid.pb.js'
import { ForgeJobWizardTypeID } from '../wizard/wizard-types.js'

// countLabel words a count with its singular or plural noun.
function countLabel(count: number, one: string, many: string): string {
  return `${count} ${count === 1 ? one : many}`
}

// useClusterIndex indexes a Cluster's snapshot for its views: Jobs newest
// first, each Job's tasks, each Worker's run count and the task count by
// state.
function useClusterIndex(snapshot: ForgeClusterSnapshot) {
  return useMemo(() => {
    const taskStates: Record<number, number> = {}
    const tasksByJob = new Map<string, ForgeClusterTaskSnapshot[]>()
    for (const task of snapshot.tasks) {
      const state = task.data.taskState ?? TaskState.TaskState_UNKNOWN
      taskStates[state] = (taskStates[state] ?? 0) + 1
      const prev = tasksByJob.get(task.jobKey) ?? []
      prev.push(task)
      tasksByJob.set(task.jobKey, prev)
    }
    const runsByWorker = new Map<string, number>()
    for (const worker of snapshot.workers) {
      const peerIds = new Set(worker.peerIds)
      runsByWorker.set(
        worker.objectKey,
        snapshot.executions.filter((e) => peerIds.has(e.data.peerId ?? ''))
          .length,
      )
    }
    const jobsByTime = snapshot.jobs.toSorted(
      (a, b) =>
        (b.data.timestamp?.getTime() ?? 0) - (a.data.timestamp?.getTime() ?? 0),
    )
    return { taskStates, tasksByJob, runsByWorker, jobsByTime }
  }, [snapshot])
}

// useClusterJobActions opens a new Job in this Cluster and starts a waiting
// one, toasting a failure of either.
function useClusterJobActions(objectKey: string) {
  const { spaceWorld, navigateToObjects } = SpaceContainerContext.useContext()
  const [creatingJob, setCreatingJob] = useState(false)
  const createJob = useCallback(async () => {
    setCreatingJob(true)
    try {
      const wizardKey = await buildWizardObjectKey(spaceWorld, 'Job')
      const configData = ForgeJobCreateOp.toBinary({
        jobKey: '',
        clusterKey: objectKey,
        taskDefs: [],
        timestamp: new Date(),
      })
      const opData = CreateWizardObjectOp.toBinary({
        objectKey: wizardKey,
        wizardTypeId: ForgeJobWizardTypeID,
        targetTypeId: 'forge/job',
        targetKeyPrefix: 'forge/job/',
        name: 'Job',
        timestamp: new Date(),
        initialStep: 1,
        initialConfigData: configData,
      })
      await spaceWorld.applyWorldOp(CreateWizardObjectOpTypeID, opData, '')
      navigateToObjects([wizardKey])
    } catch (err) {
      toast.error(
        err instanceof Error
          ? `Could not open a new Job: ${err.message}`
          : 'Could not open a new Job. Try again.',
      )
    } finally {
      setCreatingJob(false)
    }
  }, [spaceWorld, navigateToObjects, objectKey])
  const startJob = useCallback(
    async (jobKey: string) => {
      try {
        const opData = ClusterStartJobOp.toBinary({
          clusterKey: objectKey,
          jobKey,
        })
        await spaceWorld.applyWorldOp('forge/cluster/start-job', opData, '')
      } catch (err) {
        toast.error(
          err instanceof Error
            ? `Could not start the Job: ${err.message}`
            : 'Could not start the Job. Try again.',
        )
      }
    },
    [objectKey, spaceWorld],
  )
  const canCreateJob = useVisibleObjectWizardTypeSet().has('forge/job')
  const headerActions = useMemo<ViewerBarAction[] | undefined>(
    () =>
      canCreateJob
        ? [
            {
              id: 'create-job',
              label: creatingJob ? 'Opening Job' : 'Create Job',
              icon: <LuPlus />,
              onClick: () => void createJob(),
              disabled: creatingJob,
              fold: 'md',
            },
          ]
        : undefined,
    [canCreateJob, createJob, creatingJob],
  )
  return { headerActions, startJob }
}

// clusterCounts counts the Cluster's Jobs and Workers, or is null while
// nothing has read. The snapshot owns the counts, since it is what the
// lists draw; the graph links stand in only until the snapshot has read.
function clusterCounts(
  snapshot: ForgeClusterSnapshot,
  linkedJobs: number,
  linkedWorkers: number,
  loading: boolean,
): { jobs: number; workers: number } | null {
  if (loading) return null
  return {
    jobs: snapshot.jobs.length || linkedJobs,
    workers: snapshot.workers.length || linkedWorkers,
  }
}

// jobsQuietText words the Jobs view while it has no rows to draw.
function jobsQuietText(
  failed: boolean,
  loading: boolean,
  linked: number,
): string {
  if (failed) return 'Jobs could not be read'
  if (loading) return 'Loading Jobs'
  if (linked) return `${countLabel(linked, 'Job', 'Jobs')} not read yet`
  return 'No Jobs in this Cluster yet'
}

// workersQuietText words the Workers view while it has no rows to draw.
function workersQuietText(failed: boolean, loading: boolean): string {
  if (failed) return 'Workers could not be read'
  if (loading) return 'Loading Workers'
  return 'No Workers in this Cluster yet'
}

// ClusterFacts name the Cluster and count its work, with the Tasks folded
// into one line by state. counts is null until they are known. A Cluster
// can have no peer ID of its own; Workers still join it.
function ClusterFacts({
  cluster,
  counts,
  taskStates,
  objectKey,
}: {
  cluster?: Cluster
  counts: { jobs: number; workers: number } | null
  taskStates: Record<number, number>
  objectKey: string
}) {
  const tasks = Object.entries(taskStates)
    .filter(([, n]) => n > 0)
    .map(
      ([state, n]) =>
        `${n} ${forgeStatusLabel('task', Number(state)).toLowerCase()}`,
    )
  return (
    <>
      {cluster?.name && (
        <FactRow kind="text" label="Name" value={cluster.name} />
      )}
      {counts && (
        <FactRow
          kind="text"
          label="Jobs"
          value={String(counts.jobs)}
          control={null}
        />
      )}
      {counts && (
        <FactRow
          kind="text"
          label="Workers"
          value={String(counts.workers)}
          control={null}
        />
      )}
      {tasks.length > 0 && (
        <FactRow
          kind="text"
          label="Tasks"
          value={tasks.join(', ')}
          control={null}
        />
      )}
      {cluster?.peerId ? (
        <FactRow label="Controller" value={cluster.peerId} />
      ) : (
        <FactRow kind="text" label="Controller" value="None" control={null} />
      )}
      <FactRow label="Object key" value={objectKey} />
    </>
  )
}

/**
 * ForgeClusterViewer shows a Forge Cluster: the Jobs it schedules first,
 * each with its progress and a Start press while it waits, then its
 * Workers. The facts count its work by state.
 */
export function ForgeClusterViewer({
  objectInfo,
  worldState,
  objectState,
}: ObjectViewerComponentProps) {
  const objectKey = getObjectKey(objectInfo)
  const block = useForgeBlock(objectState, ClusterTypeID, Cluster)
  const cluster = block.value ?? undefined
  useObjectName(cluster?.name)
  const { headerActions, startJob } = useClusterJobActions(objectKey)

  const { entities: workers, loading: workersLoading } = useForgeLinkedEntities(
    worldState,
    objectKey,
    PRED_CLUSTER_TO_WORKER,
  )
  const { entities: jobs, loading: jobsLoading } = useForgeLinkedEntities(
    worldState,
    objectKey,
    PRED_CLUSTER_TO_JOB,
  )
  const {
    snapshot,
    loading: snapshotLoading,
    error: snapshotError,
    retry: retrySnapshot,
  } = useForgeClusterSnapshot(worldState, [objectKey])
  const { taskStates, tasksByJob, runsByWorker, jobsByTime } =
    useClusterIndex(snapshot)
  const open = useForgeOpen()
  const snapLoading = snapshotLoading && snapshot.jobs.length === 0

  const counts = clusterCounts(
    snapshot,
    jobs.length,
    workers.length,
    (jobsLoading || workersLoading) && snapLoading,
  )

  const tabs: ForgeViewerTab[] = [
    {
      id: 'jobs',
      label: 'Jobs',
      content:
        jobsByTime.length === 0 ? (
          <ForgeQuiet icon={<LuBriefcase />}>
            {jobsQuietText(
              !!snapshotError,
              snapLoading || jobsLoading,
              jobs.length,
            )}
          </ForgeQuiet>
        ) : (
          <ForgeList label="Jobs">
            {jobsByTime.map((job) => (
              <ClusterJobRow
                key={job.objectKey}
                job={job}
                tasks={tasksByJob.get(job.objectKey) ?? []}
                onOpen={open ? () => open(job.objectKey) : undefined}
                onStart={() => void startJob(job.objectKey)}
              />
            ))}
          </ForgeList>
        ),
    },
    {
      id: 'workers',
      label: 'Workers',
      content:
        snapshot.workers.length === 0 ? (
          <ForgeQuiet icon={<LuCpu />}>
            {workersQuietText(
              !!snapshotError,
              workersLoading || snapshotLoading,
            )}
          </ForgeQuiet>
        ) : (
          <ForgeList label="Workers">
            {snapshot.workers.map((worker) => (
              <ClusterWorkerRow
                key={worker.objectKey}
                worker={worker}
                runs={runsByWorker.get(worker.objectKey) ?? 0}
                onOpen={open ? () => open(worker.objectKey) : undefined}
              />
            ))}
          </ForgeList>
        ),
    },
  ]

  return (
    <ForgeViewerShell
      stateKey={objectKey}
      icon={<LuServer className="size-4" />}
      title={cluster?.name || 'Cluster'}
      description={
        counts
          ? `${countLabel(counts.jobs, 'Job', 'Jobs')}, ${countLabel(counts.workers, 'Worker', 'Workers')}`
          : undefined
      }
      headerActions={headerActions}
      notices={
        snapshotError ? (
          <ViewerNotice
            tone="alert"
            role="alert"
            actions={<RowPress label="Retry" onClick={retrySnapshot} />}
          >
            Forge could not read this Cluster's work: {snapshotError.message}
          </ViewerNotice>
        ) : null
      }
      side={{
        label: 'Cluster',
        facts: (
          <ClusterFacts
            cluster={cluster}
            counts={counts}
            taskStates={taskStates}
            objectKey={objectKey}
          />
        ),
      }}
      status={forgeBlockStatus('the cluster', block)}
      tabs={tabs}
    />
  )
}

// ClusterJobRow draws one Job: its progress or failure, age and status, and
// Start while it waits to be started.
function ClusterJobRow({
  job,
  tasks,
  onOpen,
  onStart,
}: {
  job: ForgeClusterJobSnapshot
  tasks: ForgeClusterTaskSnapshot[]
  onOpen?: () => void
  onStart: () => void
}) {
  const done = tasks.filter((t) =>
    forgeIsComplete('task', t.data.taskState),
  ).length
  const failed =
    forgeIsComplete('job', job.data.jobState) &&
    forgeOutcome(job.data.result) === 'failed'
  const name = forgeKeyName(job.objectKey, 'Job')
  const startable =
    (job.data.jobState ?? JobState.JobState_UNKNOWN) ===
    JobState.JobState_PENDING
  return (
    <ForgeRow
      icon={<LuBriefcase />}
      name={name}
      secondary={
        failed
          ? describeResult(job.data.result)
          : tasks.length === 0
            ? 'No tasks yet'
            : `${done} of ${tasks.length} tasks done`
      }
      alert={failed}
      meta={<ForgeTime date={job.data.timestamp} />}
      badge={
        <ForgeStatusBadge
          kind="job"
          state={job.data.jobState}
          result={job.data.result}
        />
      }
      trailing={
        startable ? (
          <RowPress label="Start" icon={<LuPlay />} onClick={onStart} />
        ) : null
      }
      onOpen={onOpen}
      openLabel={`Open ${name}`}
    />
  )
}

// ClusterWorkerRow draws one Worker with its identities and run count.
function ClusterWorkerRow({
  worker,
  runs,
  onOpen,
}: {
  worker: ForgeClusterWorkerSnapshot
  runs: number
  onOpen?: () => void
}) {
  const name = worker.data.name || forgeKeyName(worker.objectKey, 'Worker')
  return (
    <ForgeRow
      icon={<LuCpu />}
      name={name}
      secondary={`${countLabel(worker.peerIds.length, 'identity', 'identities')}, in ${countLabel(worker.clusterKeys.length, 'Cluster', 'Clusters')}`}
      meta={countLabel(runs, 'run', 'runs')}
      onOpen={onOpen}
      openLabel={`Open ${name}`}
    />
  )
}
