import { memo } from 'react'
import { LuActivity } from 'react-icons/lu'

import { executionLine } from './forge-runs.js'
import { ForgeRow, ForgeStatusBadge, ForgeTime } from './ForgeRow.js'
import { forgeKeyName, shortKey, useForgeOpen } from './forge-format.js'
import type { ForgeClusterExecutionSnapshot } from './useForgeClusterSnapshot.js'

// ForgeRunRow draws one execution from a cluster snapshot as the task it
// ran, the Job it belongs to or why it failed, its age and status. It
// opens the execution.
export const ForgeRunRow = memo(function ForgeRunRow({
  run,
  taskName,
}: {
  run: ForgeClusterExecutionSnapshot
  taskName?: string
}) {
  const open = useForgeOpen()
  const line = executionLine(run.data)
  const name = taskName || shortKey(run.taskKey)
  const job = forgeKeyName(run.jobKey, 'Job')
  return (
    <ForgeRow
      icon={<LuActivity />}
      name={name}
      secondary={line.alert ? line.text : `${job}, ${line.text.toLowerCase()}`}
      alert={line.alert}
      meta={<ForgeTime date={run.data.timestamp} />}
      badge={
        <ForgeStatusBadge
          kind="execution"
          state={run.data.executionState}
          result={run.data.result}
        />
      }
      onOpen={open ? () => open(run.objectKey) : undefined}
      openLabel={`Open run of ${name}`}
    />
  )
})
