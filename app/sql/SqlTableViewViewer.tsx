import { LuListFilter, LuRefreshCw } from 'react-icons/lu'

import {
  useResource,
  type Resource,
} from '@aptre/bldr-sdk/hooks/useResource.js'
import { useAccessTypedHandle } from '@s4wave/web/hooks/useAccessTypedHandle.js'
import type { ObjectViewerComponentProps } from '@s4wave/web/object/object.js'
import { getObjectKey } from '@s4wave/web/object/object.js'
import { useObjectName } from '@s4wave/web/object/object-viewer-context.js'
import { ViewerStatus } from '@s4wave/web/object/ViewerStatus.js'
import { resourceStatus } from '@s4wave/web/object/viewer-status.js'
import { ViewerBar } from '@s4wave/web/object/ViewerBar.js'

import { SqlTableView } from '@s4wave/sdk/sql/table-view/table-view.js'
import type {
  FetchRowsResponse,
  GetTableViewResponse,
  TableView,
} from '@s4wave/sdk/sql/table-view/table-view.pb.js'

import { flattenRowBatches, type SqlGridData } from './sql-cell.js'
import { SqlResultGrid } from './SqlResultGrid.js'
import { TableViewTypeID } from '@s4wave/sdk/sql/table-view/table-view_typeid.pb.js'

// SqlTableViewViewer is the full sql/table-view viewer: the persisted filter
// metadata over a typed row grid that reuses the shared result grid, with a
// refresh that re-runs the saved SELECT.
export function SqlTableViewViewer({
  objectInfo,
  worldState,
}: ObjectViewerComponentProps) {
  const objectKey = getObjectKey(objectInfo)
  const handle = useAccessTypedHandle(
    worldState,
    objectKey,
    SqlTableView,
    TableViewTypeID,
  )

  const metaResource = useResource(
    handle,
    async (tableView, signal) => {
      if (!tableView) return null
      return tableView.getTableView(signal)
    },
    [],
  )

  const rowsResource = useResource(
    handle,
    async (tableView, signal) => {
      if (!tableView) return null
      return tableView.fetchRows(signal)
    },
    [],
  )

  const view = metaResource.value?.tableView
  useObjectName(view?.displayName)
  const rows = rowsResource.value
  const data = rows
    ? {
        columns: rows.columns ?? [],
        rows: flattenRowBatches(rows.rowBatches),
        truncated: rows.truncated ?? false,
      }
    : null

  return (
    <div className="bg-background-primary flex h-full w-full flex-col">
      <ViewerBar
        icon={<LuListFilter />}
        title="Table View"
        description={
          view?.targetTableName ? (
            <span className="font-mono">{view.targetTableName}</span>
          ) : undefined
        }
        actions={[
          {
            id: 'refresh',
            label: rowsResource.loading ? 'Refreshing…' : 'Refresh',
            icon: <LuRefreshCw />,
            onClick: rowsResource.retry,
            disabled: rowsResource.loading,
          },
        ]}
      />

      {view ? <TableViewFilterBar view={view} /> : null}

      <div className="min-h-0 flex-1">
        <TableViewBody
          metaResource={metaResource}
          rowsResource={rowsResource}
          data={data}
          csvFileName={`${objectKey.replaceAll('/', '-')}.csv`}
        />
      </div>
    </div>
  )
}

/** TableViewFilterBar summarizes the projected columns, filter, and row limit of a table view. */
function TableViewFilterBar({ view }: { view: TableView }) {
  const projected = view.projectedColumns ?? []
  return (
    <div className="border-foreground/8 text-foreground-alt/70 viewer-inset-x flex shrink-0 flex-wrap items-center gap-x-4 gap-y-1 border-b py-1.5 text-xs">
      <span>
        columns:{' '}
        <span className="text-foreground font-mono">
          {projected.length ? projected.join(', ') : '*'}
        </span>
      </span>
      {view.whereExpression ? (
        <span>
          where:{' '}
          <span className="text-foreground font-mono">
            {view.whereExpression}
          </span>
        </span>
      ) : null}
      {view.rowLimit ? (
        <span>
          limit: <span className="text-foreground">{view.rowLimit}</span>
        </span>
      ) : null}
    </div>
  )
}

interface TableViewBodyProps {
  metaResource: Resource<GetTableViewResponse | null>
  rowsResource: Resource<FetchRowsResponse | null>
  data: SqlGridData | null
  csvFileName: string
}

/**
 * TableViewBody shows the row grid once rows arrive, and the read's state
 * until then. A failed read takes the body only when no rows arrived.
 * Otherwise the failure notice sits above the grid, so a failed metadata read
 * never hides rows. A resource keeps its value during a reread and drops the
 * value when that read fails, so a failed refresh shows the failure with its
 * Retry button.
 */
function TableViewBody({
  metaResource,
  rowsResource,
  data,
  csvFileName,
}: TableViewBodyProps) {
  // Without rows, the read's state is the whole body.
  const status = resourceStatus('the table view', metaResource, rowsResource)
  if (!data) return status ? <ViewerStatus {...status} /> : null

  // With rows, a failure is a notice above the grid.
  return (
    <div className="flex h-full min-h-0 flex-col">
      {status?.state === 'failed' ? <ViewerStatus {...status} /> : null}
      <div className="min-h-0 flex-1">
        <SqlResultGrid
          data={data}
          csvFileName={csvFileName}
          emptyTitle="No matching rows"
          emptyDescription="No rows match this view's filter."
        />
      </div>
    </div>
  )
}
