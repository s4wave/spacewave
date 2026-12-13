import { memo, useMemo } from 'react'
import { LuListTodo, LuPlay, LuTriangleAlert } from 'react-icons/lu'

import {
  Task,
  State,
} from '@go/github.com/s4wave/spacewave/forge/task/task.pb.js'
import { Pass } from '@go/github.com/s4wave/spacewave/forge/pass/pass.pb.js'

import { resourceContent } from '@aptre/bldr-sdk/hooks/index.js'
import { messageDecoder } from '@s4wave/sdk/world/entity-set.js'
import { useEntitySet } from '@s4wave/web/hooks/useEntitySet.js'
import type { ObjectViewerComponentProps } from '@s4wave/web/object/object.js'
import { getObjectKey } from '@s4wave/web/object/object.js'
import { useObjectName } from '@s4wave/web/object/object-viewer-context.js'
import { useForgeBlock } from '@s4wave/web/forge/useForgeBlockData.js'
import {
  ForgeViewerShell,
  type ForgeViewerTab,
} from '@s4wave/web/forge/ForgeViewerShell.js'
import { forgeBlockStatus } from '@s4wave/web/forge/forge-block-status.js'
import {
  PRED_JOB_TO_TASK,
  PRED_TASK_TO_PASS,
} from '@s4wave/web/forge/predicates.js'
import { useForgeLinkedEntities } from '@s4wave/web/forge/useForgeLinkedEntities.js'
import { ViewerNotice } from '@s4wave/web/object/ViewerNotice.js'
import { ViewerRailGlyph } from '@s4wave/web/object/ViewerSide.js'
import { getObjectDisplayName } from '@s4wave/web/space/object-tree.js'
import { FactRow } from '@s4wave/web/ui/FactList.js'

import { ForgeValueSetPanels } from './ForgeValueSetDisplay.js'
import { ForgeSetList, type ForgeSetRow } from './ForgeSetList.js'
import { ForgeLatestRun } from './ForgeLatestRun.js'
import { comparePasses } from './forge-runs.js'
import { ForgeRow, ForgeStatusBadge, ForgeTime, OpenPress } from './ForgeRow.js'
import {
  forgeKeyName,
  formatWhen,
  shortKey,
  useForgeOpen,
} from './forge-format.js'
import {
  describeResult,
  forgeIsComplete,
  forgeOutcome,
  forgeStatusLabel,
} from './forge-status.js'
import { TaskTypeID } from '../../forge/task/task_typeid.pb.js'

const passDecoder = messageDecoder(Pass)
const passIcon = <LuPlay />

// passLine is a pass row's second line: its failure, or how many
// executions it ran.
function passLine(pass: Pass): { text: string; alert: boolean } {
  if (forgeIsComplete('pass', pass.passState) && pass.result) {
    return {
      text: describeResult(pass.result),
      alert: forgeOutcome(pass.result) === 'failed',
    }
  }
  const n = pass.execStates?.length ?? 0
  const replicas = pass.replicas ?? 0
  return {
    text:
      n === 0
        ? 'No execution yet'
        : `${n} execution${n === 1 ? '' : 's'}${replicas > 1 ? ` of ${replicas}` : ''}`,
    alert: false,
  }
}

// PassRow draws one pass. It draws again only when its body changed.
export const PassRow = memo(function PassRow({
  objectKey,
  value,
}: ForgeSetRow<Pass>) {
  const open = useForgeOpen()
  const line = passLine(value)
  const name = `Pass ${value.passNonce?.toString() ?? '0'}`
  return (
    <ForgeRow
      icon={passIcon}
      name={name}
      secondary={line.text}
      alert={line.alert}
      meta={<ForgeTime date={value.timestamp} />}
      badge={
        <ForgeStatusBadge
          kind="pass"
          state={value.passState}
          result={value.result}
        />
      }
      onOpen={open ? () => open(objectKey) : undefined}
      openLabel={`Open ${name}`}
    />
  )
})

function renderPassRow(row: ForgeSetRow<Pass>) {
  return <PassRow key={row.objectKey} {...row} />
}

// TaskAlert is what the task's notice warns of, if anything.
type TaskAlert = 'failed' | 'retrying' | 'canceled' | null

// taskAlert reads what the task's notice should warn of.
function taskAlert(task?: Task): TaskAlert {
  if (task?.taskState === State.TaskState_RETRY) return 'retrying'
  if (!forgeIsComplete('task', task?.taskState)) return null
  const outcome = forgeOutcome(task?.result)
  if (outcome === 'failed') return 'failed'
  if (outcome === 'canceled') return 'canceled'
  return null
}

// TaskNotice words the task's alert: why it failed, that it is retrying,
// or that it was canceled.
function TaskNotice({ task, alert }: { task?: Task; alert: TaskAlert }) {
  switch (alert) {
    case 'failed':
      return (
        <ViewerNotice tone="alert" role="alert">
          This task failed: {describeResult(task?.result)}
        </ViewerNotice>
      )
    case 'retrying':
      return (
        <ViewerNotice tone="warning" role="status">
          The last run failed. Forge is running this task again.
        </ViewerNotice>
      )
    case 'canceled':
      return (
        <ViewerNotice tone="warning" role="status">
          This task was canceled before it finished.
        </ViewerNotice>
      )
  }
  return null
}

// TaskFacts are the task's facts: status, Job, creation, passes, replicas,
// worker, device and key.
function TaskFacts({
  task,
  jobKey,
  passCount,
  objectKey,
}: {
  task?: Task
  jobKey?: string
  passCount?: number
  objectKey: string
}) {
  const workerKey = task?.placement?.workerObjectKey
  const peer = task?.peerId || task?.placement?.peerId
  return (
    <>
      <FactRow
        kind="text"
        label="Status"
        value={forgeStatusLabel('task', task?.taskState, task?.result)}
        control={null}
      />
      {jobKey && (
        <FactRow
          kind="text"
          label="Job"
          value={forgeKeyName(jobKey, 'Job')}
          control={<OpenPress objectKey={jobKey} label="job" />}
        />
      )}
      {task?.timestamp && (
        <FactRow
          kind="text"
          label="Created"
          value={formatWhen(task.timestamp)}
          control={null}
        />
      )}
      {passCount !== undefined && (
        <FactRow
          kind="text"
          label="Passes"
          value={String(passCount)}
          control={null}
        />
      )}
      {(task?.replicas ?? 0) > 1 && (
        <FactRow
          kind="text"
          label="Replicas"
          value={String(task?.replicas)}
          control={null}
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
      {peer && <FactRow label="Device" value={peer} />}
      <FactRow label="Object key" value={objectKey} />
    </>
  )
}

/**
 * ForgeTaskViewer shows a Forge Task: its latest run and log first, then
 * its pass history and the values it reads and writes. The facts say which
 * Job it belongs to and where it runs.
 */
export function ForgeTaskViewer({
  objectInfo,
  worldState,
  objectState,
}: ObjectViewerComponentProps) {
  const objectKey = getObjectKey(objectInfo)
  const block = useForgeBlock(objectState, TaskTypeID, Task)
  const task = block.value ?? undefined
  useObjectName(task?.name)

  const passes = useEntitySet(
    worldState,
    {
      case: 'link',
      origin: objectKey,
      predicate: PRED_TASK_TO_PASS,
      direction: 'out',
    },
    passDecoder,
  )
  const passCount = resourceContent(passes)?.keys.length
  const { entities: jobs } = useForgeLinkedEntities(
    worldState,
    objectKey,
    PRED_JOB_TO_TASK,
    'in',
  )
  const jobKey = jobs[0]?.objectKey

  const tabs: ForgeViewerTab[] = useMemo(
    () => [
      {
        id: 'run',
        label: 'Latest run',
        stream: true,
        content: (
          <ForgeLatestRun worldState={worldState} taskKey={objectKey} fill />
        ),
      },
      {
        id: 'passes',
        label: 'Passes',
        content: (
          <ForgeSetList
            set={passes}
            what="the passes"
            icon={passIcon}
            loadingLabel="Loading passes"
            emptyLabel="No passes yet"
            renderRow={renderPassRow}
            compare={comparePasses}
          />
        ),
      },
      {
        id: 'values',
        label: 'Values',
        content: (
          <ForgeValueSetPanels
            valueSet={task?.valueSet}
            emptyInputsLabel="This task reads no inputs"
            emptyOutputsLabel="No outputs yet"
          />
        ),
      },
    ],
    [objectKey, passes, task?.valueSet, worldState],
  )

  const alert = taskAlert(task)

  return (
    <ForgeViewerShell
      stateKey={objectKey}
      icon={<LuListTodo className="size-4" />}
      title={task?.name || shortKey(objectKey)}
      badge={
        task ? (
          <ForgeStatusBadge
            kind="task"
            state={task.taskState}
            result={task.result}
          />
        ) : undefined
      }
      description={
        jobKey ? `Task in ${forgeKeyName(jobKey, 'a Job')}` : undefined
      }
      notices={<TaskNotice task={task} alert={alert} />}
      side={{
        label: 'Task',
        facts: (
          <TaskFacts
            task={task}
            jobKey={jobKey}
            passCount={passCount}
            objectKey={objectKey}
          />
        ),
        rail:
          alert === 'failed' || alert === 'retrying' ? (
            <ViewerRailGlyph
              label={alert === 'failed' ? 'Task failed' : 'Task retrying'}
              icon={<LuTriangleAlert className="text-destructive" />}
            />
          ) : null,
      }}
      status={forgeBlockStatus('the task', block)}
      tabs={tabs}
    />
  )
}
