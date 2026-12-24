import { useCallback, useMemo, useState } from 'react'
import { LuChevronDown, LuChevronUp, LuDownload } from 'react-icons/lu'

import { cn } from '@s4wave/web/style/utils.js'
import { Button } from '@s4wave/web/ui/button.js'
import { EmptyState } from '@s4wave/web/ui/EmptyState.js'
import { StatusChip } from '@s4wave/web/ui/table/StatusChip.js'

import {
  columnName,
  compareCells,
  isNullCell,
  formatCell,
  SQL_NULL,
  toCsv,
  type SqlGridData,
} from './sql-cell.js'

const PAGE_SIZE = 100

interface SqlResultGridProps {
  data: SqlGridData
  // emptyTitle labels the empty grid state.
  emptyTitle?: string
  // emptyDescription describes the empty grid state.
  emptyDescription?: string
  // csvFileName is the downloaded CSV's filename. Omit the filename to hide the
  // export action.
  csvFileName?: string
}

// rangeLabel counts the rows the grid holds and names the ones on this page.
function rangeLabel(total: number, first: number, last: number): string {
  if (total === 0) return 'No rows'
  if (total === 1) return '1 row'
  if (first === 1 && last === total) return `${total} rows`
  return `Rows ${first}–${last} of ${total}`
}

// Sort is the column the reader sorted the result by, and its direction.
// Without one the rows keep the query's order.
type Sort = { column: number; desc: boolean }

// nextSort is the sort after a press on a column's header: ascending, then
// descending, then back to the query's order.
function nextSort(sort: Sort | null, column: number): Sort | null {
  if (sort?.column !== column) return { column, desc: false }
  return sort.desc ? null : { column, desc: true }
}

// SqlResultGrid renders a typed SQL result as a paged table, styling NULL cells
// distinctly and offering a client-side CSV export of the visible result. Rows
// are buffered by the caller, so paging and sorting are local, not a server
// fetch; a header press sorts the rows the result holds.
export function SqlResultGrid({
  data,
  emptyTitle = 'No rows',
  emptyDescription = 'The query returned no rows.',
  csvFileName,
}: SqlResultGridProps) {
  const [page, setPage] = useState(0)
  const [sort, setSort] = useState<Sort | null>(null)

  // Sort a copy of the rows; the sort is stable, so ties keep query order.
  const rows = useMemo(() => {
    if (!sort) return data.rows
    const sign = sort.desc ? -1 : 1
    return data.rows.toSorted(
      (a, b) =>
        sign * compareCells(a.values?.[sort.column], b.values?.[sort.column]),
    )
  }, [data.rows, sort])

  const pageCount = Math.max(1, Math.ceil(data.rows.length / PAGE_SIZE))
  const safePage = Math.min(page, pageCount - 1)
  const pageRows = useMemo(() => {
    const start = safePage * PAGE_SIZE
    return rows.slice(start, start + PAGE_SIZE)
  }, [rows, safePage])

  const handlePrev = useCallback(() => setPage((p) => Math.max(0, p - 1)), [])
  const handleNext = useCallback(
    () => setPage((p) => Math.min(pageCount - 1, p + 1)),
    [pageCount],
  )

  // A new sort starts at the first page.
  const handleSort = useCallback((column: number) => {
    setSort((prev) => nextSort(prev, column))
    setPage(0)
  }, [])

  const handleExport = useCallback(() => {
    if (!csvFileName) return
    const blob = new Blob([toCsv({ ...data, rows })], {
      type: 'text/csv;charset=utf-8',
    })
    const url = URL.createObjectURL(blob)
    const link = document.createElement('a')
    link.href = url
    link.download = csvFileName
    link.click()
    URL.revokeObjectURL(url)
  }, [csvFileName, data, rows])

  if (data.columns.length === 0 && data.rows.length === 0) {
    return (
      <EmptyState
        variant="compact"
        title={emptyTitle}
        description={emptyDescription}
      />
    )
  }

  const firstRow = data.rows.length === 0 ? 0 : safePage * PAGE_SIZE + 1
  const lastRow = Math.min(data.rows.length, (safePage + 1) * PAGE_SIZE)

  return (
    <div className="flex h-full min-h-0 flex-col">
      <div className="border-foreground/8 flex shrink-0 flex-wrap items-center gap-x-2 gap-y-1 border-b px-3 py-1.5">
        <span
          data-testid="sql-grid-range"
          className="text-foreground-alt/60 min-w-0 text-xs tabular-nums"
        >
          {rangeLabel(data.rows.length, firstRow, lastRow)}
        </span>
        {data.truncated ? (
          <span
            data-testid="sql-grid-truncated"
            title="The query returned more rows than the result keeps, so a sort orders only the rows kept."
          >
            <StatusChip tone="warning">Stopped at the row limit</StatusChip>
          </span>
        ) : null}
        {pageCount > 1 ? (
          <div className="ml-auto flex items-center gap-1">
            <Button
              variant="ghost"
              onClick={handlePrev}
              disabled={safePage === 0}
              size="toolbarSm"
            >
              Previous
            </Button>
            <span className="text-foreground-alt/60 text-xs whitespace-nowrap tabular-nums">
              Page {safePage + 1} of {pageCount}
            </span>
            <Button
              variant="ghost"
              onClick={handleNext}
              disabled={safePage >= pageCount - 1}
              size="toolbarSm"
            >
              Next
            </Button>
          </div>
        ) : null}
        {csvFileName ? (
          <Button
            variant="outline"
            onClick={handleExport}
            disabled={data.rows.length === 0}
            size="xs"
            className={cn(pageCount <= 1 && 'ml-auto')}
          >
            <LuDownload className="size-3" />
            Download CSV
          </Button>
        ) : null}
      </div>
      <div className="min-h-0 flex-1 overflow-auto">
        <table className="w-full border-collapse text-left text-xs">
          <thead className="bg-background-primary sticky top-0 z-10">
            <tr className="border-foreground/8 border-b">
              <th
                aria-label="Row number"
                className="text-foreground-alt/60 w-10 px-2 py-1.5 text-right font-medium tabular-nums"
              >
                #
              </th>
              {data.columns.map((column, index) => (
                <SortHeader
                  // Result columns are a fixed schema and may share names (a
                  // join projecting the same column twice), so the positional
                  // index is the stable column identity.
                  // eslint-disable-next-line react-doctor/no-array-index-as-key
                  key={`${columnName(column, index)}-${index}`}
                  name={columnName(column, index)}
                  type={column.databaseTypeName}
                  sorted={sort?.column === index ? sort : null}
                  onSort={() => handleSort(index)}
                />
              ))}
            </tr>
          </thead>
          <tbody>
            {pageRows.map((row, rowIndex) => (
              <tr
                key={safePage * PAGE_SIZE + rowIndex}
                className="border-foreground/5 hover:bg-foreground/5 border-b"
              >
                <td className="text-foreground-alt/60 px-2 py-1 text-right tabular-nums">
                  {safePage * PAGE_SIZE + rowIndex + 1}
                </td>
                {data.columns.map((_column, colIndex) => {
                  const value = row.values?.[colIndex]
                  const isNull = isNullCell(value)
                  return (
                    <td
                      key={colIndex}
                      className={cn(
                        'text-foreground max-w-md truncate px-3 py-1 font-mono',
                        isNull && 'text-foreground-alt/60 italic',
                      )}
                      title={formatCell(value)}
                    >
                      {isNull ? SQL_NULL : formatCell(value)}
                    </td>
                  )
                })}
              </tr>
            ))}
          </tbody>
        </table>
      </div>
    </div>
  )
}

// SortHeader is one column's header: a press that sorts by the column, with
// the direction it sorts in when it does.
function SortHeader({
  name,
  type,
  sorted,
  onSort,
}: {
  name: string
  type?: string
  sorted: Sort | null
  onSort: () => void
}) {
  const Chevron = sorted?.desc ? LuChevronUp : LuChevronDown
  return (
    <th
      aria-sort={sorted ? (sorted.desc ? 'descending' : 'ascending') : 'none'}
      className="p-0 font-medium whitespace-nowrap"
      title={type || undefined}
    >
      <button
        type="button"
        onClick={onSort}
        className={cn(
          'hover:text-foreground focus-visible:ring-ring flex w-full cursor-pointer items-center gap-1 px-3 py-1.5 text-left outline-none focus-visible:ring-2 focus-visible:ring-inset',
          sorted ? 'text-foreground' : 'text-foreground-alt',
        )}
      >
        {name}
        {sorted ? <Chevron aria-hidden className="size-3 shrink-0" /> : null}
      </button>
    </th>
  )
}
