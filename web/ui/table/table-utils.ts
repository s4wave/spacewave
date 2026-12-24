import type { ReactNode } from 'react'

// TableStep is a width of the table's own container, in rem, from which a
// column shows: DESIGN.md's table steps. 0 is every width.
export type TableStep = 0 | 16 | 22 | 28 | 40

// tableSteps are the steps a column can show from, narrowest first.
export const tableSteps: readonly TableStep[] = [16, 22, 28, 40]

// TableColumn is one column of a Table over records of type T.
export interface TableColumn<T> {
  // key identifies the column in the sort state. It is unique in the table.
  key: string
  // label heads the column and labels its value among the shed facts.
  label: string
  // text is the record's value as text: the cell, its title, the fact the
  // column leaves when it sheds, and the sort unless compare is given.
  text: (row: T) => string
  // cell draws the value when plain text is not enough, such as a glyph.
  cell?: (row: T) => ReactNode
  // kind says how the value gives way: an id (a hash, key, path or URL)
  // shortens in its middle. Text ends in an ellipsis. Defaults to text.
  kind?: 'id' | 'text'
  // minWidth is the column's width in rem. It is not used for the first
  // column, which takes the rest of the row and keeps viewer-name.
  minWidth?: number
  // grow lets the column take a share of the spare width with the first, for
  // values that often outrun minWidth. It never changes the column's step.
  grow?: boolean
  // priority orders the columns by when they appear as the table widens,
  // lowest first. Defaults to the column's place. Not used for the first
  // column.
  priority?: number
  // end aligns the value to the row's end, as for a number.
  end?: boolean
  // compare orders two records for a sort by this column.
  compare?: (a: T, b: T) => number
}

// The layout widths rowPadRem, nameRem and gapRem are in rem and determine each
// column's step: the row's inline padding, the list's padding, and the classic
// scrollbar's 6px, the identifying column's floor (viewer-name), and the gap
// before each further column.
const rowPadRem = 1.5 + 0.25 + 0.375
const nameRem = 7.5
const gapRem = 0.75

// columnSteps gives each column the step it shows from: the first column
// always, then, in priority order, the first step that holds the column with
// every column before it. A column no step holds gets null and shows only as
// a fact of the selected row.
export function columnSteps<T>(
  columns: readonly TableColumn<T>[],
): (TableStep | null)[] {
  // Walk the further columns by priority, adding each one's width.
  const order = columns
    .map((column, index) => ({ column, index }))
    .slice(1)
    .sort(
      (a, b) =>
        (a.column.priority ?? a.index) - (b.column.priority ?? b.index) ||
        a.index - b.index,
    )
  const steps: (TableStep | null)[] = columns.map(() => 0)
  let need = rowPadRem + nameRem
  for (const { column, index } of order) {
    need += gapRem + (column.minWidth ?? 6)
    steps[index] = tableSteps.find((step) => step >= need) ?? null
  }
  return steps
}

// sortedColumn is the index of the column a sort key references. A key no
// column has, such as one a stored state kept after its column left, sorts by
// the first column, so the header and the order agree.
export function sortedColumn<T>(
  columns: readonly TableColumn<T>[],
  sortKey: string | undefined,
): number {
  return Math.max(
    columns.findIndex((c) => c.key === sortKey),
    0,
  )
}

// tagGap is the space between two tag chips, in pixels, matching gap-1.
const tagGap = 4

// fitTags counts how many tags fit in avail pixels, leaving room for a "+N" chip
// of width more whenever any are left over.
export function fitTags(
  widths: readonly number[],
  more: number,
  avail: number,
): number {
  let used = 0
  for (let i = 0; i < widths.length; i++) {
    const next = used + (i > 0 ? tagGap : 0) + widths[i]
    const rest = i + 1 < widths.length ? tagGap + more : 0
    if (next + rest > avail) return i
    used = next
  }
  return widths.length
}
