import { afterEach, describe, expect, it } from 'vitest'
import { cleanup, render, screen } from '@testing-library/react'
import userEvent from '@testing-library/user-event'

import type { SqlValue } from '@go/github.com/s4wave/spacewave/db/sql/sql.pb.js'

import { SqlResultGrid } from './SqlResultGrid.js'

const strVal = (s: string): SqlValue => ({
  value: { case: 'strValue', value: s },
})
const intVal = (n: number): SqlValue => ({
  value: { case: 'intValue', value: BigInt(n) },
})

// columnText reads the grid's cells of one column, top to bottom.
const columnText = (col: number) =>
  Array.from(document.querySelectorAll('tbody tr')).map(
    (tr) => tr.children[col + 1]?.textContent,
  )

describe('SqlResultGrid', () => {
  afterEach(cleanup)

  it('renders columns, rows, and NULL cells distinctly', () => {
    render(
      <SqlResultGrid
        data={{
          columns: [{ name: 'name' }, { name: 'role' }],
          rows: [{ values: [strVal('ada'), {}] }],
          truncated: false,
        }}
      />,
    )
    expect(screen.getByText('name')).toBeTruthy()
    expect(screen.getByText('ada')).toBeTruthy()
    const nulls = screen.getAllByText('NULL')
    expect(nulls.length).toBeGreaterThan(0)
  })

  it('shows an empty state when there are no rows or columns', () => {
    render(
      <SqlResultGrid
        data={{ columns: [], rows: [], truncated: false }}
        emptyTitle="Nothing here"
      />,
    )
    expect(screen.getByText('Nothing here')).toBeTruthy()
  })

  it('reports a truncated result', () => {
    render(
      <SqlResultGrid
        data={{
          columns: [{ name: 'a' }],
          rows: [{ values: [strVal('1')] }],
          truncated: true,
        }}
      />,
    )
    expect(screen.getByTestId('sql-grid-truncated').textContent).toBe(
      'Stopped at the row limit',
    )
    expect(screen.getByTestId('sql-grid-range').textContent).toBe('1 row')
  })

  it('names the rows on each page and pages in plain words', async () => {
    const user = userEvent.setup()
    render(
      <SqlResultGrid
        data={{
          columns: [{ name: 'n' }],
          rows: Array.from({ length: 150 }, (_, i) => ({
            values: [strVal(String(i))],
          })),
          truncated: false,
        }}
        csvFileName="result.csv"
      />,
    )
    expect(screen.getByTestId('sql-grid-range').textContent).toBe(
      'Rows 1–100 of 150',
    )
    expect(screen.getByText('Page 1 of 2')).toBeTruthy()
    expect(screen.getByText('Download CSV')).toBeTruthy()

    await user.click(screen.getByText('Next'))
    expect(screen.getByTestId('sql-grid-range').textContent).toBe(
      'Rows 101–150 of 150',
    )
    expect(screen.getByText<HTMLButtonElement>('Previous').disabled).toBe(false)
  })

  it('sorts by a header up, down, then back to the query order', async () => {
    const user = userEvent.setup()
    render(
      <SqlResultGrid
        data={{
          columns: [{ name: 'n' }],
          rows: [10, 9, 100]
            .map((n) => ({ values: [intVal(n)] }))
            .concat({
              values: [{}],
            }),
          truncated: false,
        }}
      />,
    )
    const header = screen.getByRole('columnheader', { name: 'n' })
    expect(columnText(0)).toEqual(['10', '9', '100', 'NULL'])

    await user.click(screen.getByRole('button', { name: 'n' }))
    expect(header.getAttribute('aria-sort')).toBe('ascending')
    expect(columnText(0)).toEqual(['9', '10', '100', 'NULL'])

    await user.click(screen.getByRole('button', { name: 'n' }))
    expect(header.getAttribute('aria-sort')).toBe('descending')
    expect(columnText(0)).toEqual(['NULL', '100', '10', '9'])

    await user.click(screen.getByRole('button', { name: 'n' }))
    expect(header.getAttribute('aria-sort')).toBe('none')
    expect(columnText(0)).toEqual(['10', '9', '100', 'NULL'])
  })
})
