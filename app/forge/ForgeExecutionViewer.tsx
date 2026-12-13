import { useMemo } from 'react'
import { LuActivity } from 'react-icons/lu'

import { Execution } from '@go/github.com/s4wave/spacewave/forge/execution/execution.pb.js'

import type { ObjectViewerComponentProps } from '@s4wave/web/object/object.js'
import { getObjectKey } from '@s4wave/web/object/object.js'
import { useForgeBlock } from '@s4wave/web/forge/useForgeBlockData.js'
import {
  ForgeViewerShell,
  type ForgeViewerTab,
} from '@s4wave/web/forge/ForgeViewerShell.js'
import { forgeBlockStatus } from '@s4wave/web/forge/forge-block-status.js'
import { PRED_PASS_TO_EXECUTION } from '@s4wave/web/forge/predicates.js'
import { useForgeLinkedEntities } from '@s4wave/web/forge/useForgeLinkedEntities.js'
import { ViewerNotice } from '@s4wave/web/object/ViewerNotice.js'
import { FactRow } from '@s4wave/web/ui/FactList.js'

import { ExecutionLog } from './ExecutionLog.js'
import { ForgeValueSetDisplay } from './ForgeValueSetDisplay.js'
import { waitingText } from './forge-execution-waiting.js'
import { ForgeStatusBadge, OpenPress } from './ForgeRow.js'
import { formatAge, formatWhen, shortKey, shortPeer } from './forge-format.js'
import {
  describeResult,
  forgeIsComplete,
  forgeOutcome,
  forgeStatusLabel,
} from './forge-status.js'
import { ExecutionTypeID } from '../../forge/execution/execution_typeid.pb.js'

// ExecutionLog moved to its own module; this path keeps re-exporting it.
export { ExecutionLog }

// ExecutionNotice says what blocks the run while it waits, or why it failed
// once it completes.
function ExecutionNotice({ execution }: { execution?: Execution }) {
  const waiting = waitingText(execution?.waiting)
  if (waiting) return <ViewerNotice role="status">{waiting}</ViewerNotice>
  const complete = forgeIsComplete('execution', execution?.executionState)
  if (!complete || forgeOutcome(execution?.result) !== 'failed') return null
  return (
    <ViewerNotice tone="alert" role="alert" testId="forge-execution-failed">
      {describeResult(execution?.result)}
    </ViewerNotice>
  )
}

// ExecutionFacts are the run's facts: its status, pass, start, worker,
// device, lease while it runs, log size and key.
function ExecutionFacts({
  execution,
  passKey,
  objectKey,
}: {
  execution?: Execution
  passKey?: string
  objectKey: string
}) {
  const complete = forgeIsComplete('execution', execution?.executionState)
  const peer = execution?.peerId || execution?.placement?.peerId
  const workerKey = execution?.placement?.workerObjectKey
  const claim = execution?.claim
  const lines = execution?.logEntries?.length ?? 0
  return (
    <>
      <FactRow
        kind="text"
        label="Status"
        value={forgeStatusLabel(
          'execution',
          execution?.executionState,
          execution?.result,
        )}
        control={null}
      />
      {passKey && (
        <FactRow
          kind="text"
          label="Pass"
          value={shortKey(passKey)}
          control={<OpenPress objectKey={passKey} label="pass" />}
        />
      )}
      {execution?.timestamp && (
        <FactRow
          kind="text"
          label="Started"
          value={formatWhen(execution.timestamp)}
          control={null}
        />
      )}
      {workerKey && (
        <FactRow
          kind="text"
          label="Worker"
          value={shortKey(workerKey)}
          control={<OpenPress objectKey={workerKey} label="worker" />}
        />
      )}
      {peer && <FactRow label="Device" value={peer} />}
      {claim?.leaseExpiresAt && !complete && (
        <FactRow
          kind="text"
          label="Lease"
          value={`Claim ${claim.epoch?.toString() ?? '0'}, ends ${formatAge(claim.leaseExpiresAt)}`}
          control={null}
        />
      )}
      <FactRow
        kind="text"
        label="Log"
        value={`${lines} line${lines === 1 ? '' : 's'}`}
        control={null}
      />
      <FactRow label="Object key" value={objectKey} />
    </>
  )
}

/**
 * ForgeExecutionViewer shows one Forge Execution: one worker's run of a
 * pass. Its log fills the pane, opened at the tail; the inputs and outputs
 * are the other views, and the facts sit behind Details so the log keeps
 * the width.
 */
export function ForgeExecutionViewer({
  objectInfo,
  worldState,
  objectState,
}: ObjectViewerComponentProps) {
  const objectKey = getObjectKey(objectInfo)
  const block = useForgeBlock(objectState, ExecutionTypeID, Execution)
  const execution = block.value ?? undefined
  const { entities: passes } = useForgeLinkedEntities(
    worldState,
    objectKey,
    PRED_PASS_TO_EXECUTION,
    'in',
  )
  const passKey = passes[0]?.objectKey

  const tabs: ForgeViewerTab[] = useMemo(
    () => [
      {
        id: 'logs',
        label: 'Log',
        stream: true,
        content: <ExecutionLog logEntries={execution?.logEntries} />,
      },
      {
        id: 'inputs',
        label: 'Inputs',
        content: (
          <ForgeValueSetDisplay
            title="Inputs"
            values={execution?.valueSet?.inputs}
            emptyLabel="This run read no inputs"
          />
        ),
      },
      {
        id: 'outputs',
        label: 'Outputs',
        content: (
          <ForgeValueSetDisplay
            title="Outputs"
            values={execution?.valueSet?.outputs}
            emptyLabel="No outputs yet"
          />
        ),
      },
    ],
    [execution],
  )

  const peer = execution?.peerId || execution?.placement?.peerId
  const description = [
    peer ? `on ${shortPeer(peer)}` : 'not placed yet',
    execution?.timestamp ? `started ${formatAge(execution.timestamp)}` : '',
  ]
    .filter(Boolean)
    .join(', ')

  return (
    <ForgeViewerShell
      stateKey={objectKey}
      icon={<LuActivity className="size-4" />}
      title="Execution"
      badge={
        execution ? (
          <ForgeStatusBadge
            kind="execution"
            state={execution.executionState}
            result={execution.result}
          />
        ) : undefined
      }
      description={execution ? `Run ${description}` : undefined}
      details={{
        label: 'Execution',
        facts: (
          <ExecutionFacts
            execution={execution}
            passKey={passKey}
            objectKey={objectKey}
          />
        ),
      }}
      status={forgeBlockStatus('the execution', block)}
      notices={<ExecutionNotice execution={execution} />}
      tabs={tabs}
    />
  )
}
