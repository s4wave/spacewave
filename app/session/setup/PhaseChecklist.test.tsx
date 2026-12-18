import { afterEach, describe, expect, it } from 'vitest'
import { cleanup, render, screen } from '@testing-library/react'

import { PhaseChecklist } from './PhaseChecklist.js'

describe('PhaseChecklist', () => {
  afterEach(() => {
    cleanup()
  })

  it('renders one task per phase in order and marks where each stands', () => {
    // A done phase shows its pill; the active one runs; the rest wait.
    render(
      <PhaseChecklist
        phases={[
          { label: 'Create', done: true },
          { label: 'Mount', done: false, active: true },
          { label: 'Populate', done: false },
        ]}
      />,
    )
    const rows = screen.getAllByRole('listitem')
    expect(rows.map((r) => r.textContent)).toEqual([
      'CreateDone',
      '2Mount',
      '3Populate',
    ])
    expect(screen.getByLabelText('Step 2, running')).toBeDefined()
    expect(screen.getByLabelText('Step 3, waiting')).toBeDefined()
  })
})
