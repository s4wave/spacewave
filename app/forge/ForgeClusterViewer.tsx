/* eslint-disable react-doctor/no-giant-component */
import { useCallback, useMemo, useState } from 'react'
import {
  LuServer,
  LuCpu,
  LuBriefcase,
  LuListTodo,
  LuPlay,
  LuPlus,
} from 'react-icons/lu'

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
import { ForgeEntityList } from '@s4wave/web/forge/ForgeEntityList.js'
import { ForgeEntityLink } from '@s4wave/web/forge/ForgeEntityLink.js'
import {
  PRED_CLUSTER_TO_JOB,
  PRED_CLUSTER_TO_WORKER,
} from '@s4wave/web/forge/predicates.js'
import { StateBadge } from '@s4wave/web/forge/StateBadge.js'
import { InfoCard } from '@s4wave/web/ui/InfoCard.js'
import { FigureStrip } from '@s4wave/web/ui/FigureStrip.js'
import { FactRow } from '@s4wave/web/ui/FactList.js'
import { LoadingCard } from '@s4wave/web/ui/loading/LoadingCard.js'
import { DashboardButton } from '@s4wave/web/ui/DashboardButton.js'
import { ViewerSectionHeading } from '@s4wave/web/object/ViewerNotice.js'
import { SpaceContainerContext } from '@s4wave/web/contexts/space-container-context.js'
import { toast } from '@s4wave/web/ui/toast.js'
import { CreateWizardObjectOp } from '@s4wave/sdk/world/wizard/wizard.pb.js'
import { ForgeJobCreateOp } from '@s4wave/core/forge/job/job.pb.js'
import { buildWizardObjectKey } from '@s4wave/app/space/create-op-builders.js'
import { useForgeClusterSnapshot } from './useForgeClusterSnapshot.js'
import { useVisibleObjectWizardTypeSet } from '../space/useVisibleObjectWizardTypeSet.js'
import { CreateWizardObjectOpTypeID } from '@s4wave/sdk/world/wizard/wizard_typeid.pb.js'
import { ClusterTypeID } from '../../forge/cluster/cluster_typeid.pb.js'
import { ForgeJobWizardTypeID } from '../wizard/wizard-types.js'

// jobStateLabels words a Job's state for its badge. StateBadge takes its
// tone from these words, so Complete and Retrying keep those stems.
const jobStateLabels: Record<number, string> = {
  [JobState.JobState_UNKNOWN]: 'Not started',
  [JobState.JobState_PENDING]: 'Waiting',
  [JobState.JobState_RUNNING]: 'Running',
  [JobState.JobState_COMPLETE]: 'Complete',
}

// taskStateLabels words a Task's state for its count and badge.
const taskStateLabels: Record<number, string> = {
  [TaskState.TaskState_UNKNOWN]: 'Not started',
  [TaskState.TaskState_PENDING]: 'Waiting',
  [TaskState.TaskState_RUNNING]: 'Running',
  [TaskState.TaskState_CHECKING]: 'Checking',
  [TaskState.TaskState_COMPLETE]: 'Complete',
  [TaskState.TaskState_RETRY]: 'Retrying',
}

// countLabel words a count with its singular or plural noun.
function countLabel(count: number, one: string, many: string): string {
  return `${count} ${count === 1 ? one : many}`
}

// ForgeClusterViewer displays a Forge Cluster entity with tabbed layout.
export function ForgeClusterViewer({
  objectInfo,
  worldState,
  objectState,
}: ObjectViewerComponentProps) {
  const objectKey = getObjectKey(objectInfo)
  const block = useForgeBlock(objectState, ClusterTypeID, Cluster)
  const cluster = block.value ?? undefined
  useObjectName(cluster?.name)
  const { spaceWorld, navigateToObjects } = SpaceContainerContext.useContext()
  const [creatingJob, setCreatingJob] = useState(false)
  const visibleWizardTypeSet = useVisibleObjectWizardTypeSet()
  const canCreateJob = visibleWizardTypeSet.has('forge/job')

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
  const taskStateCounts = useMemo(() => {
    const counts: Record<number, number> = {}
    for (const task of snapshot.tasks) {
      const state = task.data.taskState ?? TaskState.TaskState_UNKNOWN
      counts[state] = (counts[state] ?? 0) + 1
    }
    return counts
  }, [snapshot.tasks])
  const workerExecutionCounts = useMemo(() => {
    const counts = new Map<string, number>()
    for (const worker of snapshot.workers) {
      const peerIds = new Set(worker.peerIds)
      const count = snapshot.executions.filter((execution) =>
        peerIds.has(execution.data.peerId ?? ''),
      ).length
      counts.set(worker.objectKey, count)
    }
    return counts
  }, [snapshot.executions, snapshot.workers])
  const snapshotTasks = snapshot.tasks
  const tasksByJobKey = useMemo(() => {
    const map = new Map<string, typeof snapshotTasks>()
    for (const task of snapshotTasks) {
      const prev = map.get(task.jobKey) ?? []
      prev.push(task)
      map.set(task.jobKey, prev)
    }
    return map
  }, [snapshotTasks])

  const handleCreateJob = useCallback(async () => {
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
  const handleStartJob = useCallback(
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

  const tabs: ForgeViewerTab[] = useMemo(
    () => [
      {
        id: 'overview',
        label: 'Overview',
        content: (
          <div className="space-y-3">
            <FigureStrip
              figures={[
                {
                  label: 'Workers',
                  value: workersLoading ? '-' : workers.length,
                },
                { label: 'Jobs', value: jobsLoading ? '-' : jobs.length },
              ]}
            />
            <InfoCard
              icon={
                <LuListTodo
                  aria-hidden
                  className="text-foreground-alt/60 size-3.5"
                />
              }
              title="Tasks by state"
            >
              {snapshotError ? (
                <LoadingCard
                  view={{
                    state: 'error',
                    title: 'Task progress unavailable',
                    detail: "Forge could not read this Cluster's work.",
                    error: snapshotError.message,
                    onRetry: retrySnapshot,
                  }}
                />
              ) : snapshotLoading ? (
                <div className="text-foreground-alt/50 text-xs">
                  Loading task progress…
                </div>
              ) : snapshot.tasks.length === 0 ? (
                <div className="text-foreground-alt/50 text-xs">
                  No tasks yet. Tasks show here once a Job in this Cluster has
                  them.
                </div>
              ) : (
                <div className="grid grid-cols-2 gap-2 sm:grid-cols-3">
                  {Object.entries(taskStateLabels).map(([state, label]) => (
                    <div
                      key={state}
                      className="border-foreground/6 bg-background-card/30 rounded-lg border px-3 py-2"
                    >
                      <div className="text-foreground-alt/60 text-xs">
                        {label}
                      </div>
                      <div className="text-foreground mt-1 text-lg font-semibold tabular-nums">
                        {taskStateCounts[Number(state)] ?? 0}
                      </div>
                    </div>
                  ))}
                </div>
              )}
            </InfoCard>
          </div>
        ),
      },
      {
        id: 'workers',
        label: 'Workers',
        content: snapshotError ? (
          <LoadingCard
            view={{
              state: 'error',
              title: 'Workers unavailable',
              detail: "Forge could not read this Cluster's Workers.",
              error: snapshotError.message,
              onRetry: retrySnapshot,
            }}
          />
        ) : snapshot.workers.length === 0 ? (
          <ForgeEntityList
            entities={workers}
            loading={workersLoading || snapshotLoading}
            icon={<LuCpu className="size-3 shrink-0" />}
            loadingLabel="Loading Workers…"
            emptyLabel="No Workers in this Cluster yet"
          />
        ) : (
          <div className="space-y-2">
            <ViewerSectionHeading
              icon={<LuCpu />}
              count={snapshot.workers.length}
              ruled={false}
              inset="none"
            >
              Workers
            </ViewerSectionHeading>
            {snapshot.workers.map((worker) => (
              <div
                key={worker.objectKey}
                className="border-foreground/6 bg-background-card/30 hover:border-foreground/12 hover:bg-background-card/50 space-y-2 rounded-lg border px-3.5 py-2.5 transition duration-150"
              >
                <div className="flex flex-wrap items-center justify-between gap-x-3 gap-y-1">
                  <ForgeEntityLink
                    objectKey={worker.objectKey}
                    className="text-foreground min-w-0 text-sm font-medium break-all"
                  >
                    {worker.data.name || worker.objectKey}
                  </ForgeEntityLink>
                  <div className="text-foreground-alt/50 text-xs">
                    {countLabel(
                      workerExecutionCounts.get(worker.objectKey) ?? 0,
                      'run',
                      'runs',
                    )}
                  </div>
                </div>
                <div className="text-foreground-alt/50 flex flex-wrap gap-x-3 gap-y-1 text-xs">
                  <span>
                    {countLabel(
                      worker.peerIds.length,
                      'identity',
                      'identities',
                    )}
                  </span>
                  <span>
                    {worker.clusterKeys.length === 1
                      ? 'In 1 Cluster'
                      : `In ${worker.clusterKeys.length} Clusters`}
                  </span>
                </div>
              </div>
            ))}
          </div>
        ),
      },
      {
        id: 'jobs',
        label: 'Jobs',
        content: (
          <div className="space-y-3">
            {canCreateJob && (
              <div className="flex flex-wrap justify-end gap-2">
                <DashboardButton
                  icon={<LuPlus className="size-3.5" />}
                  onClick={() => {
                    void handleCreateJob()
                  }}
                  disabled={creatingJob}
                >
                  {creatingJob ? 'Opening Job…' : 'Create Job'}
                </DashboardButton>
              </div>
            )}
            {snapshotError ? (
              <LoadingCard
                view={{
                  state: 'error',
                  title: 'Jobs unavailable',
                  detail: "Forge could not read this Cluster's Jobs.",
                  error: snapshotError.message,
                  onRetry: retrySnapshot,
                }}
              />
            ) : snapshot.jobs.length === 0 ? (
              <ForgeEntityList
                entities={jobs}
                loading={jobsLoading || snapshotLoading}
                icon={<LuBriefcase className="size-3 shrink-0" />}
                loadingLabel="Loading Jobs…"
                emptyLabel="No Jobs in this Cluster yet"
              />
            ) : (
              <div className="space-y-2">
                {snapshot.jobs.map((job) => {
                  const jobTasks = tasksByJobKey.get(job.objectKey) ?? []
                  const completeTasks = jobTasks.filter(
                    (task) =>
                      (task.data.taskState ?? TaskState.TaskState_UNKNOWN) ===
                      TaskState.TaskState_COMPLETE,
                  ).length
                  const progressPercent =
                    jobTasks.length === 0
                      ? 0
                      : Math.round((completeTasks / jobTasks.length) * 100)
                  const startable =
                    (job.data.jobState ?? JobState.JobState_UNKNOWN) ===
                    JobState.JobState_PENDING
                  return (
                    <div
                      key={job.objectKey}
                      className="border-foreground/6 bg-background-card/30 hover:border-foreground/12 hover:bg-background-card/50 space-y-3 rounded-lg border px-3.5 py-2.5 transition duration-150"
                    >
                      <div className="flex flex-wrap items-center justify-between gap-x-3 gap-y-1">
                        <div className="min-w-0">
                          <ForgeEntityLink
                            objectKey={job.objectKey}
                            className="text-foreground truncate text-sm font-medium"
                          />
                          <div className="text-foreground-alt/50 mt-1 text-xs">
                            {jobTasks.length === 0
                              ? 'No tasks yet'
                              : `${completeTasks} of ${jobTasks.length} tasks complete`}
                          </div>
                        </div>
                        <StateBadge
                          state={job.data.jobState ?? 0}
                          labels={jobStateLabels}
                        />
                      </div>
                      <div className="bg-foreground/8 h-1.5 w-full overflow-hidden rounded-full">
                        <div
                          className="bg-brand progress-fill h-full"
                          style={{
                            '--progress-width': `${progressPercent}%`,
                          }}
                        />
                      </div>
                      {startable && (
                        <div className="flex flex-wrap justify-end gap-2">
                          <DashboardButton
                            icon={<LuPlay className="size-3.5" />}
                            onClick={() => {
                              void handleStartJob(job.objectKey)
                            }}
                          >
                            Start Job
                          </DashboardButton>
                        </div>
                      )}
                    </div>
                  )
                })}
              </div>
            )}
          </div>
        ),
      },
    ],
    [
      canCreateJob,
      creatingJob,
      handleCreateJob,
      handleStartJob,
      jobs,
      jobsLoading,
      retrySnapshot,
      snapshotError,
      snapshot.jobs,
      snapshot.tasks,
      snapshot.workers,
      snapshotLoading,
      taskStateCounts,
      tasksByJobKey,
      workerExecutionCounts,
      workers,
      workersLoading,
    ],
  )

  // Details lists the cluster's identity behind the bar. Workers can join
  // a cluster that has no peer ID of its own.
  const facts = (
    <>
      {cluster?.name && (
        <FactRow kind="text" label="Name" value={cluster.name} />
      )}
      <FactRow label="Object Key" value={objectKey} />
      {cluster?.peerId ? (
        <FactRow label="Peer ID" value={cluster.peerId} />
      ) : (
        <FactRow kind="text" label="Peer ID" value="None" />
      )}
    </>
  )

  return (
    <ForgeViewerShell
      stateKey={objectKey}
      icon={<LuServer className="size-4" />}
      title={cluster?.name || 'Cluster'}
      details={{ label: 'Cluster', facts }}
      status={forgeBlockStatus('the cluster', block)}
      tabs={tabs}
    />
  )
}
