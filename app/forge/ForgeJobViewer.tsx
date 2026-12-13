/* eslint-disable react-doctor/no-giant-component */
import { memo, useCallback, useMemo, useState, type ReactNode } from 'react'
import {
  LuArrowRight,
  LuBriefcase,
  LuGitBranch,
  LuListTodo,
  LuPlus,
  LuTriangleAlert,
} from 'react-icons/lu'

import { Job } from '@go/github.com/s4wave/spacewave/forge/job/job.pb.js'
import {
  Task,
  State as TaskState,
} from '@go/github.com/s4wave/spacewave/forge/task/task.pb.js'

import type { ObjectViewerComponentProps } from '@s4wave/web/object/object.js'
import { getObjectKey } from '@s4wave/web/object/object.js'
import type { ViewerBarAction } from '@s4wave/web/object/ViewerBar.js'
import { useForgeBlock } from '@s4wave/web/forge/useForgeBlockData.js'
import {
  ForgeViewerShell,
  type ForgeViewerTab,
} from '@s4wave/web/forge/ForgeViewerShell.js'
import { forgeBlockStatus } from '@s4wave/web/forge/forge-block-status.js'
import {
  PRED_CLUSTER_TO_JOB,
  PRED_JOB_TO_TASK,
} from '@s4wave/web/forge/predicates.js'
import { useForgeLinkedEntities } from '@s4wave/web/forge/useForgeLinkedEntities.js'
import { ViewerNotice } from '@s4wave/web/object/ViewerNotice.js'
import { ViewerRailGlyph } from '@s4wave/web/object/ViewerSide.js'
import { FactRow } from '@s4wave/web/ui/FactList.js'
import { SpaceContainerContext } from '@s4wave/web/contexts/space-container-context.js'
import { toast } from '@s4wave/web/ui/toast.js'
import { CreateWizardObjectOp } from '@s4wave/sdk/world/wizard/wizard.pb.js'
import { ForgeTaskCreateOp } from '@s4wave/core/forge/task/task.pb.js'
import { buildWizardObjectKey } from '@s4wave/app/space/create-op-builders.js'
import { messageDecoder } from '@s4wave/sdk/world/entity-set.js'
import { resourceContent } from '@aptre/bldr-sdk/hooks/index.js'
import type { Resource } from '@aptre/bldr-sdk/hooks/useResource.js'
import type { IWorldState } from '@s4wave/sdk/world/world-state.js'
import { entitySetRows, useEntitySet } from '@s4wave/web/hooks/useEntitySet.js'
import { getObjectDisplayName } from '@s4wave/web/space/object-tree.js'
import { ForgeSetList, type ForgeSetRow } from './ForgeSetList.js'
import { ForgeLatestRun } from './ForgeLatestRun.js'
import {
  ForgeList,
  ForgeQuiet,
  ForgeRow,
  ForgeStatusBadge,
  ForgeTime,
  OpenPress,
} from './ForgeRow.js'
import {
  forgeKeyName,
  formatWhen,
  shortKey,
  shortPeer,
  useForgeOpen,
} from './forge-format.js'
import {
  describeResult,
  forgeIsComplete,
  forgeOutcome,
  forgeStatusLabel,
} from './forge-status.js'
import { useForgeTaskDependencyGraph } from './useForgeTaskDependencyGraph.js'
import { useVisibleObjectWizardTypeSet } from '../space/useVisibleObjectWizardTypeSet.js'
import { CreateWizardObjectOpTypeID } from '@s4wave/sdk/world/wizard/wizard_typeid.pb.js'
import { JobTypeID } from '../../forge/job/job_typeid.pb.js'
import { ForgeTaskWizardTypeID } from '../wizard/wizard-types.js'

// dependencyKindLabels words how one task leads to another.
const dependencyKindLabels: Record<string, string> = {
  subtask: 'Subtask',
  cached: 'Reuses cached result',
}

const taskDecoder = messageDecoder(Task)

const taskIcon = <LuListTodo />

// taskLine is a task row's second line: its failure, or what it is doing.
function taskLine(task: Task): { text: string; alert: boolean } {
  const state = task.taskState ?? TaskState.TaskState_UNKNOWN
  const pass = task.passNonce ? ` pass ${task.passNonce.toString()}` : ''
  if (forgeIsComplete('task', state)) {
    const outcome = forgeOutcome(task.result)
    return { text: describeResult(task.result), alert: outcome === 'failed' }
  }
  switch (state) {
    case TaskState.TaskState_RUNNING:
      return {
        text: task.peerId
          ? `Running${pass} on ${shortPeer(task.peerId)}`
          : `Running${pass}`,
        alert: false,
      }
    case TaskState.TaskState_CHECKING:
      return {
        text: `Checking the result of${pass || ' the run'}`,
        alert: false,
      }
    case TaskState.TaskState_RETRY:
      return { text: `Retrying after${pass || ' a failed run'}`, alert: true }
    case TaskState.TaskState_PENDING:
      return { text: 'Waiting for a worker', alert: false }
  }
  return { text: 'Not started', alert: false }
}

// TaskRow draws one task, which opens in place to its latest run. It draws
// again only when that task's body or its disclosure changes.
const TaskRow = memo(function TaskRow({
  objectKey,
  value,
  worldState,
  expanded,
  onToggle,
}: ForgeSetRow<Task> & {
  worldState: Resource<IWorldState>
  expanded: boolean
  onToggle: (key: string) => void
}) {
  const open = useForgeOpen()
  const line = taskLine(value)
  const name = value.name || shortKey(objectKey)
  return (
    <ForgeRow
      testId="forge-task-row"
      icon={taskIcon}
      name={name}
      secondary={line.text}
      alert={line.alert}
      meta={<ForgeTime date={value.timestamp} />}
      badge={
        <ForgeStatusBadge
          kind="task"
          state={value.taskState}
          result={value.result}
        />
      }
      onOpen={open ? () => open(objectKey) : undefined}
      openLabel={`Open task ${name}`}
      expanded={expanded}
      onToggle={() => onToggle(objectKey)}
    >
      <ForgeLatestRun worldState={worldState} taskKey={objectKey} />
    </ForgeRow>
  )
})

// useAddTaskAction is the bar's Add Task press, which opens the task
// wizard for this Job, or undefined where tasks cannot be created.
function useAddTaskAction(objectKey: string): ViewerBarAction[] | undefined {
  const { spaceWorld, navigateToObjects } = SpaceContainerContext.useContext()
  const [creatingTask, setCreatingTask] = useState(false)
  const canCreateTask = useVisibleObjectWizardTypeSet().has('forge/task')
  const handleAddTask = useCallback(async () => {
    setCreatingTask(true)
    try {
      const wizardKey = await buildWizardObjectKey(spaceWorld, 'Task')
      const configData = ForgeTaskCreateOp.toBinary({
        taskKey: '',
        name: '',
        jobKey: objectKey,
        timestamp: new Date(),
      })
      const opData = CreateWizardObjectOp.toBinary({
        objectKey: wizardKey,
        wizardTypeId: ForgeTaskWizardTypeID,
        targetTypeId: 'forge/task',
        targetKeyPrefix: 'forge/task/',
        name: 'Task',
        timestamp: new Date(),
        initialStep: 1,
        initialConfigData: configData,
      })
      await spaceWorld.applyWorldOp(CreateWizardObjectOpTypeID, opData, '')
      navigateToObjects([wizardKey])
    } catch (err) {
      toast.error(
        err instanceof Error
          ? `Could not open a new Task: ${err.message}`
          : 'Could not open a new Task. Try again.',
      )
    } finally {
      setCreatingTask(false)
    }
  }, [spaceWorld, navigateToObjects, objectKey])
  return useMemo(
    () =>
      canCreateTask
        ? [
            {
              id: 'add-task',
              label: creatingTask ? 'Opening Task' : 'Add Task',
              icon: <LuPlus />,
              onClick: () => void handleAddTask(),
              disabled: creatingTask,
              fold: 'md' as const,
            },
          ]
        : undefined,
    [canCreateTask, creatingTask, handleAddTask],
  )
}

// useTaskRows draws the task rows with their disclosures. toggled holds
// the person's disclosures; a key not in it takes the default, which opens
// the only task of a one-task Job.
function useTaskRows(
  worldState: Resource<IWorldState>,
  taskCount: number,
): (row: ForgeSetRow<Task>) => ReactNode {
  const [toggled, setToggled] = useState<Record<string, boolean>>({})
  const onToggle = useCallback(
    (key: string) =>
      setToggled((prev) => ({
        ...prev,
        [key]: !(prev[key] ?? taskCount === 1),
      })),
    [taskCount],
  )
  return useCallback(
    (row: ForgeSetRow<Task>) => (
      <TaskRow
        key={row.objectKey}
        {...row}
        worldState={worldState}
        expanded={toggled[row.objectKey] ?? taskCount === 1}
        onToggle={onToggle}
      />
    ),
    [onToggle, taskCount, toggled, worldState],
  )
}

// jobProgress says how far the Job got, or how many tasks failed.
function jobProgress(total: number, done: number, failed: number): string {
  if (total === 0) return 'No tasks'
  if (total === 1) {
    if (failed) return '1 task, failed'
    return done ? '1 task, done' : '1 task'
  }
  if (failed) return `${failed} of ${total} tasks failed`
  return `${done} of ${total} tasks done`
}

// JobFacts say what the Job is, how it ended and where it ran. The Job's
// own error can differ from its failing task's, so it shows here too.
function JobFacts({
  job,
  clusterKey,
  objectKey,
}: {
  job?: Job
  clusterKey?: string
  objectKey: string
}) {
  const workerKey = job?.placement?.workerObjectKey
  const devicePeer = job?.placement?.peerId
  const failed =
    forgeIsComplete('job', job?.jobState) &&
    forgeOutcome(job?.result) === 'failed'
  return (
    <>
      <FactRow
        kind="text"
        label="Status"
        value={forgeStatusLabel('job', job?.jobState, job?.result)}
        control={null}
      />
      {failed && (
        <FactRow
          kind="text"
          label="Error"
          value={describeResult(job?.result)}
        />
      )}
      {job?.timestamp && (
        <FactRow
          kind="text"
          label="Created"
          value={formatWhen(job.timestamp)}
          control={null}
        />
      )}
      {clusterKey && (
        <FactRow
          kind="text"
          label="Cluster"
          value={getObjectDisplayName(clusterKey)}
          control={<OpenPress objectKey={clusterKey} label="cluster" />}
        />
      )}
      {workerKey && (
        <FactRow
          kind="text"
          label="Worker"
          value={getObjectDisplayName(workerKey)}
          control={<OpenPress objectKey={workerKey} label="worker" />}
        />
      )}
      {devicePeer && <FactRow label="Device" value={devicePeer} />}
      <FactRow label="Object key" value={objectKey} />
    </>
  )
}

// JobNotice says how an ended Job ended, above the tasks. A failed one
// names the failing task, so the person knows which row to open.
function JobNotice({
  job,
  firstFailed,
}: {
  job?: Job
  firstFailed?: ForgeSetRow<Task>
}) {
  if (!job || !forgeIsComplete('job', job.jobState)) return null
  const outcome = forgeOutcome(job.result)
  if (outcome === 'canceled') {
    return (
      <ViewerNotice tone="warning" role="status">
        This Job was canceled before it finished.
      </ViewerNotice>
    )
  }
  if (outcome !== 'failed') return null
  return (
    <ViewerNotice tone="alert" role="alert" testId="forge-job-failed">
      {firstFailed
        ? `${firstFailed.value.name || shortKey(firstFailed.objectKey)} failed: ${describeResult(firstFailed.value.result)}`
        : `This Job failed: ${describeResult(job.result)}`}
    </ViewerNotice>
  )
}

/**
 * ForgeJobViewer shows a Forge Job: what it is, how it ended and where it
 * ran, then its tasks. Each task opens in place to its latest run and log,
 * so a failed Job shows its failing step without leaving the viewer.
 */
export function ForgeJobViewer({
  objectInfo,
  worldState,
  objectState,
}: ObjectViewerComponentProps) {
  const objectKey = getObjectKey(objectInfo)
  const block = useForgeBlock(objectState, JobTypeID, Job)
  const job = block.value ?? undefined
  const headerActions = useAddTaskAction(objectKey)

  const tasks = useEntitySet(
    worldState,
    {
      case: 'link',
      origin: objectKey,
      predicate: PRED_JOB_TO_TASK,
      direction: 'out',
    },
    taskDecoder,
  )
  const taskSet = resourceContent(tasks)
  const taskCount = taskSet?.keys.length ?? 0
  const { edges: taskEdges, loading: taskEdgesLoading } =
    useForgeTaskDependencyGraph(worldState, objectKey)
  const { entities: clusters } = useForgeLinkedEntities(
    worldState,
    objectKey,
    PRED_CLUSTER_TO_JOB,
    'in',
  )
  const renderTaskRow = useTaskRows(worldState, taskCount)

  const { done, failedTasks } = useMemo(() => {
    const rows = entitySetRows(taskSet)
    const complete = rows.filter((t) =>
      forgeIsComplete('task', t.value.taskState),
    )
    return {
      done: complete.length,
      failedTasks: complete.filter(
        (t) => forgeOutcome(t.value.result) === 'failed',
      ),
    }
  }, [taskSet])

  const tabs: ForgeViewerTab[] = [
    {
      id: 'tasks',
      label: 'Tasks',
      content: (
        <ForgeSetList
          set={tasks}
          what="the tasks"
          icon={taskIcon}
          loadingLabel="Loading tasks"
          emptyLabel="No tasks in this Job yet"
          renderRow={renderTaskRow}
        />
      ),
    },
  ]
  if (taskCount > 1) {
    tabs.push({
      id: 'order',
      label: 'Order',
      content: (
        <TaskOrder
          edges={taskEdges}
          loading={taskEdgesLoading}
          names={(key) => taskSet?.rows.get(key)?.value?.name || shortKey(key)}
        />
      ),
    })
  }

  // The description says how far the Job got and where it runs.
  const workerKey = job?.placement?.workerObjectKey
  const description = [
    taskSet ? jobProgress(taskCount, done, failedTasks.length) : undefined,
    workerKey ? `on ${getObjectDisplayName(workerKey)}` : undefined,
  ]
    .filter(Boolean)
    .join(' ')
  const failed =
    forgeIsComplete('job', job?.jobState) &&
    forgeOutcome(job?.result) === 'failed'

  return (
    <ForgeViewerShell
      stateKey={objectKey}
      icon={<LuBriefcase className="size-4" />}
      title={forgeKeyName(objectKey, 'Job')}
      badge={
        job ? (
          <ForgeStatusBadge
            kind="job"
            state={job.jobState}
            result={job.result}
          />
        ) : undefined
      }
      description={description || undefined}
      headerActions={headerActions}
      notices={<JobNotice job={job} firstFailed={failedTasks[0]} />}
      side={{
        label: 'Job',
        facts: (
          <JobFacts
            job={job}
            clusterKey={clusters[0]?.objectKey}
            objectKey={objectKey}
          />
        ),
        rail: failed ? (
          <ViewerRailGlyph
            label="Job failed"
            icon={<LuTriangleAlert className="text-destructive" />}
          />
        ) : null,
      }}
      status={forgeBlockStatus('the job', block)}
      tabs={tabs}
    />
  )
}

// TaskOrder lists which task waits on which.
function TaskOrder({
  edges,
  loading,
  names,
}: {
  edges: { from: string; to: string; kind: string }[]
  loading: boolean
  names: (key: string) => string
}) {
  if (loading && edges.length === 0) {
    return <ForgeQuiet icon={<LuGitBranch />}>Loading task order</ForgeQuiet>
  }
  if (edges.length === 0) {
    return (
      <ForgeQuiet icon={<LuGitBranch />}>No task waits on another.</ForgeQuiet>
    )
  }
  return (
    <ForgeList label="Task order">
      {edges.map((edge) => (
        <li
          key={`${edge.kind}:${edge.from}:${edge.to}`}
          className="border-foreground/6 viewer-inset-x min-h-viewer-fact-row grid-cols-forge-edge grid items-center gap-x-2 border-b py-1 text-xs last:border-b-0"
        >
          <LuGitBranch
            aria-hidden
            className="text-foreground-alt mx-auto size-3.5"
          />
          <span className="text-foreground flex min-w-0 items-center gap-1.5">
            <span className="truncate">{names(edge.from)}</span>
            <LuArrowRight
              aria-label="leads to"
              className="text-foreground-alt size-3 shrink-0"
            />
            <span className="truncate">{names(edge.to)}</span>
          </span>
          <span className="text-foreground-alt">
            {dependencyKindLabels[edge.kind] ?? edge.kind}
          </span>
        </li>
      ))}
    </ForgeList>
  )
}
