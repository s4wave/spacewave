import { cleanup, fireEvent, render, screen } from '@testing-library/react'
import { afterEach, describe, expect, it } from 'vitest'

import { FaqList } from './FaqList.js'

const items = [
  { question: 'Is it free?', answer: 'Yes, forever.' },
  { question: 'Is it open?', answer: 'Yes, all of it.' },
]

// expanded reads whether a question's press reports its answer as open.
function expanded(name: string) {
  return screen.getByRole('button', { name }).getAttribute('aria-expanded')
}

describe('FaqList', () => {
  afterEach(cleanup)

  it('opens the first answer and keeps at most one open', () => {
    render(<FaqList items={items} />)
    expect(expanded('Is it free?')).toBe('true')
    expect(expanded('Is it open?')).toBe('false')

    fireEvent.click(screen.getByRole('button', { name: 'Is it open?' }))
    expect(expanded('Is it free?')).toBe('false')
    expect(expanded('Is it open?')).toBe('true')

    fireEvent.click(screen.getByRole('button', { name: 'Is it open?' }))
    expect(expanded('Is it open?')).toBe('false')
  })

  it('takes a closed answer out of the tab order', () => {
    render(<FaqList items={items} />)
    expect(screen.getByText('Yes, forever.').closest('[inert]')).toBeNull()
    expect(screen.getByText('Yes, all of it.').closest('[inert]')).toBeTruthy()
  })
})
