import { memo, useMemo } from 'react'
import { LuActivity, LuArrowRight, LuPlay } from 'react-icons/lu'

import type { Resource } from '@aptre/bldr-sdk/hooks/useResource.js'
import { resourceContent } from '@aptre/bldr-sdk/hooks/index.js'
import { Execution } from '@go/github.com/s4wave/spacewave/forge/execution/execution.pb.js'
import { Pass } from '@go/github.com/s4wave/spacewave/forge/pass/pass.pb.js'
import { messageDecoder } from '@s4wave/sdk/world/entity-set.js'
import type { IWorldState } from '@s4wave/sdk/world/world-state.js'
import {
  PRED_PASS_TO_EXECUTION,
  PRED_TASK_TO_PASS,
} from '@s4wave/web/forge/predicates.js'
import { entitySetRows, useEntitySet } from '@s4wave/web/hooks/useEntitySet.js'
import { resourceStatus } from '@s4wave/web/object/viewer-status.js'
import { ViewerStatus } from '@s4wave/web/object/ViewerStatus.js'
import { cn } from '@s4wave/web/style/utils.js'
import { LoadingInline } from '@s4wave/web/ui/loading/LoadingInline.js'

import { ExecutionLog } from './ExecutionLog.js'
import { forgeIsComplete } from './forge-status.js'
import { currentPass, executionLine } from './forge-runs.js'
import {
  ForgeList,
  ForgeQuiet,
  ForgeRow,
  ForgeStatusBadge,
  ForgeTime,
} from './ForgeRow.js'
import { shortPeer, useForgeOpen } from './forge-format.js'
import type { ForgeSetRow } from './ForgeSetList.js'

const passDecoder = messageDecoder(Pass)
const executionDecoder = messageDecoder(Execution)

// compareExecutions puts working executions first, then the newest.
function compareExecutions(
  a: ForgeSetRow<Execution>,
  b: ForgeSetRow<Execution>,
): number {
  const ad = forgeIsComplete('execution', a.value.executionState) ? 1 : 0
  const bd = forgeIsComplete('execution', b.value.executionState) ? 1 : 0
  if (ad !== bd) return ad - bd
  return (
    (b.value.timestamp?.getTime() ?? 0) - (a.value.timestamp?.getTime() ?? 0)
  )
}

// ExecutionRow draws one execution: where it runs, its state and age.
export const ExecutionRow = memo(function ExecutionRow({
  objectKey,
  value,
}: ForgeSetRow<Execution>) {
  const open = useForgeOpen()
  const line = executionLine(value)
  const peer = value.peerId || value.placement?.peerId
  const name = peer ? `Run on ${shortPeer(peer)}` : 'Run not placed yet'
  return (
    <ForgeRow
      icon={<LuActivity />}
      name={name}
      secondary={line.text}
      alert={line.alert}
      meta={<ForgeTime date={value.timestamp} />}
      badge={
        <ForgeStatusBadge
          kind="execution"
          state={value.executionState}
          result={value.result}
        />
      }
      onOpen={open ? () => open(objectKey) : undefined}
      openLabel={`Open execution ${name}`}
    />
  )
})

// ForgeLatestRunProps configures a ForgeLatestRun.
export interface ForgeLatestRunProps {
  worldState: Resource<IWorldState>
  taskKey: string
  // fill lets the log take the rest of the pane, for the Task viewer's run
  // view. Otherwise the log tail is capped, for a row opened in a list.
  fill?: boolean
}

// ForgeLatestRun shows a Task's current run in place: the pass, each
// execution with its state, and the log of the one working now or last. It
// follows Task to Pass to Execution so the person reads what ran and why it
// failed without opening three viewers.
export function ForgeLatestRun({
  worldState,
  taskKey,
  fill,
}: ForgeLatestRunProps) {
  const passes = useEntitySet(
    worldState,
    {
      case: 'link',
      origin: taskKey,
      predicate: PRED_TASK_TO_PASS,
      direction: 'out',
    },
    passDecoder,
  )
  const passSet = resourceContent(passes)
  const rows = useMemo(() => entitySetRows(passSet), [passSet])
  const pass = useMemo(() => currentPass(rows), [rows])
  const status = resourceStatus('the passes', passes)

  if (!passSet) {
    if (status?.state === 'failed') return <ViewerStatus {...status} />
    return (
      <ForgeQuiet>
        <LoadingInline label="Loading the run" size="sm" tone="subtle" />
      </ForgeQuiet>
    )
  }
  if (!pass) {
    return (
      <ForgeQuiet icon={<LuPlay />}>
        {passSet.complete ? 'Not run yet' : 'Loading the run'}
      </ForgeQuiet>
    )
  }
  return (
    <PassRun
      worldState={worldState}
      pass={pass}
      passCount={rows.length}
      fill={fill}
    />
  )
}

// PassRun lists one pass's executions and the log of the current one.
// heading leaves out the pass line, for the Pass viewer, whose bar names
// the pass.
export function PassRun({
  worldState,
  pass,
  passCount,
  fill,
  heading = true,
}: {
  worldState: Resource<IWorldState>
  pass: ForgeSetRow<Pass>
  passCount: number
  fill?: boolean
  heading?: boolean
}) {
  const open = useForgeOpen()
  const executions = useEntitySet(
    worldState,
    {
      case: 'link',
      origin: pass.objectKey,
      predicate: PRED_PASS_TO_EXECUTION,
      direction: 'out',
    },
    executionDecoder,
  )
  const execSet = resourceContent(executions)
  const rows = useMemo(
    () => entitySetRows(execSet).toSorted(compareExecutions),
    [execSet],
  )
  const latest = rows[0]
  const nonce = pass.value.passNonce?.toString() ?? '0'
  const label = `Pass ${nonce}${passCount > 1 ? ` of ${passCount}` : ''}`

  return (
    <div className={cn('flex flex-col', fill && 'min-h-0 flex-1')}>
      {heading && (
        <div className="viewer-inset-x min-h-viewer-fact-row text-foreground-alt flex items-center gap-2 py-1 text-xs">
          <LuPlay aria-hidden className="size-3.5 shrink-0" />
          <span className="min-w-0 flex-1 truncate">
            {label}
            {pass.value.timestamp ? (
              <>
                {', started '}
                <ForgeTime date={pass.value.timestamp} />
              </>
            ) : null}
          </span>
          {open ? (
            <button
              type="button"
              onClick={() => open(pass.objectKey)}
              className="focus-ring hover:text-foreground hover:bg-foreground/5 inline-flex h-6 shrink-0 items-center gap-1 rounded px-1.5 transition-colors"
            >
              Open pass
              <LuArrowRight aria-hidden className="size-3" />
            </button>
          ) : null}
        </div>
      )}
      {!execSet ? (
        <ForgeQuiet>
          <LoadingInline label="Loading executions" size="sm" tone="subtle" />
        </ForgeQuiet>
      ) : rows.length === 0 ? (
        <ForgeQuiet icon={<LuActivity />}>
          {execSet.complete
            ? 'No worker has picked this up yet'
            : 'Loading executions'}
        </ForgeQuiet>
      ) : (
        <>
          <ForgeList label="Executions">
            {rows.map((row) => (
              <ExecutionRow key={row.objectKey} {...row} />
            ))}
          </ForgeList>
          <div
            className={cn(
              'border-foreground/6 flex min-h-0 flex-col border-t',
              fill ? 'flex-1' : 'max-h-60',
            )}
          >
            <ExecutionLog
              logEntries={latest?.value.logEntries}
              empty={<ForgeQuiet>No log output yet</ForgeQuiet>}
            />
          </div>
        </>
      )}
    </div>
  )
}
