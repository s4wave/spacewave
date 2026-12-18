import { afterEach, describe, expect, it, vi } from 'vitest'
import { cleanup, fireEvent, render, screen } from '@testing-library/react'

import { StatusChip } from './StatusChip.js'
import { TableFilters } from './TableFilters.js'
import { TagList } from './TagList.js'
import { fitTags } from './table-utils.js'

afterEach(cleanup)

describe('fitTags', () => {
  it('fits every tag that has room, with no "+N" chip', () => {
    // Two 40px tags and a 4px gap fill 84px exactly.
    expect(fitTags([40, 40], 20, 84)).toBe(2)
  })

  it('leaves room for the "+N" chip while tags are left over', () => {
    // The second tag fits alone but not with the 20px chip after it.
    expect(fitTags([40, 40, 40], 20, 100)).toBe(1)
  })

  it('fits none in a cell too narrow for the first tag and the chip', () => {
    // The chip still shows, so the count says every tag is hidden.
    expect(fitTags([40, 40], 20, 50)).toBe(0)
  })
})

describe('TableFilters', () => {
  it('presses the chip that is on and reports another', () => {
    // One chip is pressed; a click names the chip, the owner decides.
    const onChange = vi.fn()
    render(
      <TableFilters
        label="Filter tasks"
        value="all"
        filters={[
          { key: 'all', label: 'All', count: 3 },
          { key: 'done', label: 'Completed', count: 1, tone: 'success' },
        ]}
        onChange={onChange}
      />,
    )

    // All is on and Completed is off.
    const all = screen.getByRole('button', { name: /All/ })
    const done = screen.getByRole('button', { name: /Completed/ })
    expect(all.getAttribute('aria-pressed')).toBe('true')
    expect(done.getAttribute('aria-pressed')).toBe('false')

    // A click reports Completed and leaves the change to the owner.
    fireEvent.click(done)
    expect(onChange).toHaveBeenCalledWith('done')

    // The chips are one named group.
    expect(screen.getByRole('group', { name: 'Filter tasks' })).toBeTruthy()
  })
})

describe('StatusChip', () => {
  it('says the status in words, tinted by its tone', () => {
    // The tone repeats the words; it never stands in for them.
    render(<StatusChip tone="success">Completed</StatusChip>)
    expect(screen.getByText('Completed').className).toContain('text-success')
  })
})

describe('TagList', () => {
  it('lists every tag in the cell title', () => {
    // Tags the width hides stay readable in the title.
    render(
      <TagList
        label="Categories"
        tags={[{ label: 'Design' }, { label: 'Billing', tone: 'info' }]}
      />,
    )
    expect(screen.getByTitle('Categories: Design, Billing')).toBeTruthy()
  })
})
