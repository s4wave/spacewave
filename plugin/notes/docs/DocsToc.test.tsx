import { cleanup, render, screen } from '@testing-library/react'
import { afterEach, describe, expect, it } from 'vitest'

import DocsToc from './DocsToc.js'

describe('DocsToc', () => {
  afterEach(() => cleanup())

  it('lists Markdown headings', () => {
    render(<DocsToc content={'# Overview\n## Details\n'} />)

    expect(screen.getByRole('button', { name: 'Overview' })).toBeDefined()
    expect(screen.getByRole('button', { name: 'Details' })).toBeDefined()
  })
})
