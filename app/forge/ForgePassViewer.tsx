import { useMemo } from 'react'
import { LuPlay, LuTriangleAlert } from 'react-icons/lu'

import { Pass } from '@go/github.com/s4wave/spacewave/forge/pass/pass.pb.js'

import type { ObjectViewerComponentProps } from '@s4wave/web/object/object.js'
import { getObjectKey } from '@s4wave/web/object/object.js'
import { useForgeBlock } from '@s4wave/web/forge/useForgeBlockData.js'
import {
  ForgeViewerShell,
  type ForgeViewerTab,
} from '@s4wave/web/forge/ForgeViewerShell.js'
import { forgeBlockStatus } from '@s4wave/web/forge/forge-block-status.js'
import { PRED_TASK_TO_PASS } from '@s4wave/web/forge/predicates.js'
import { useForgeLinkedEntities } from '@s4wave/web/forge/useForgeLinkedEntities.js'
import { ViewerNotice } from '@s4wave/web/object/ViewerNotice.js'
import { ViewerRailGlyph } from '@s4wave/web/object/ViewerSide.js'
import { FactRow } from '@s4wave/web/ui/FactList.js'

import { ForgeValueSetPanels } from './ForgeValueSetDisplay.js'
import { PassRun } from './ForgeLatestRun.js'
import { ForgeStatusBadge, OpenPress } from './ForgeRow.js'
import { formatWhen, shortKey } from './forge-format.js'
import {
  describeResult,
  forgeIsComplete,
  forgeOutcome,
  forgeStatusLabel,
} from './forge-status.js'
import { PassTypeID } from '../../forge/pass/pass_typeid.pb.js'

/**
 * ForgePassViewer shows one Forge Pass: one attempt at a Task. Its
 * executions and the current one's log come first, then the values the
 * pass read and wrote.
 */
export function ForgePassViewer({
  objectInfo,
  worldState,
  objectState,
}: ObjectViewerComponentProps) {
  const objectKey = getObjectKey(objectInfo)
  const block = useForgeBlock(objectState, PassTypeID, Pass)
  const pass = block.value ?? undefined
  const { entities: tasks } = useForgeLinkedEntities(
    worldState,
    objectKey,
    PRED_TASK_TO_PASS,
    'in',
  )
  const taskKey = tasks[0]?.objectKey
  const nonce = pass?.passNonce?.toString() ?? '0'

  const tabs: ForgeViewerTab[] = useMemo(
    () => [
      {
        id: 'run',
        label: 'Executions',
        stream: true,
        content: pass ? (
          <PassRun
            worldState={worldState}
            pass={{ objectKey, value: pass }}
            passCount={1}
            heading={false}
            fill
          />
        ) : null,
      },
      {
        id: 'values',
        label: 'Values',
        content: (
          <ForgeValueSetPanels
            valueSet={pass?.valueSet}
            emptyInputsLabel="This pass read no inputs"
            emptyOutputsLabel="No outputs yet"
          />
        ),
      },
    ],
    [objectKey, pass, worldState],
  )

  const complete = forgeIsComplete('pass', pass?.passState)
  const failed = complete && forgeOutcome(pass?.result) === 'failed'
  const execCount = pass?.execStates?.length ?? 0
  const workerKey = pass?.placement?.workerObjectKey

  const facts = (
    <>
      <FactRow
        kind="text"
        label="Status"
        value={forgeStatusLabel('pass', pass?.passState, pass?.result)}
        control={null}
      />
      {taskKey && (
        <FactRow
          kind="text"
          label="Task"
          value={shortKey(taskKey)}
          control={<OpenPress objectKey={taskKey} label="task" />}
        />
      )}
      {pass?.timestamp && (
        <FactRow
          kind="text"
          label="Started"
          value={formatWhen(pass.timestamp)}
          control={null}
        />
      )}
      <FactRow
        kind="text"
        label="Executions"
        value={`${execCount}${(pass?.replicas ?? 0) > 1 ? ` of ${pass?.replicas}` : ''}`}
        control={null}
      />
      {workerKey && (
        <FactRow
          kind="text"
          label="Worker"
          value={shortKey(workerKey)}
          control={<OpenPress objectKey={workerKey} label="worker" />}
        />
      )}
      {pass?.peerId && <FactRow label="Device" value={pass.peerId} />}
      <FactRow label="Object key" value={objectKey} />
    </>
  )

  return (
    <ForgeViewerShell
      stateKey={objectKey}
      icon={<LuPlay className="size-4" />}
      title={`Pass ${nonce}`}
      badge={
        pass ? (
          <ForgeStatusBadge
            kind="pass"
            state={pass.passState}
            result={pass.result}
          />
        ) : undefined
      }
      description={
        taskKey ? `Attempt ${nonce} of task ${shortKey(taskKey)}` : undefined
      }
      notices={
        failed ? (
          <ViewerNotice tone="alert" role="alert">
            This pass failed: {describeResult(pass?.result)}
          </ViewerNotice>
        ) : null
      }
      side={{
        label: 'Pass',
        facts,
        rail: failed ? (
          <ViewerRailGlyph
            label="Pass failed"
            icon={<LuTriangleAlert className="text-destructive" />}
          />
        ) : null,
      }}
      status={forgeBlockStatus('the pass', block)}
      tabs={tabs}
    />
  )
}
