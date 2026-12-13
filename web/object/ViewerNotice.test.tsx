import { cleanup, fireEvent, render, screen } from '@testing-library/react'
import { LuTrash2 } from 'react-icons/lu'
import { afterEach, describe, expect, it, vi } from 'vitest'

import { ViewerNotice, ViewerSectionHeading } from './ViewerNotice.js'

describe('ViewerNotice', () => {
  afterEach(() => {
    cleanup()
  })

  it('announces its text under the role and test id it is given', () => {
    // A status notice reads its text under its role.
    render(
      <ViewerNotice testId="news" role="status">
        Another Device changed this.
      </ViewerNotice>,
    )

    // The row carries the test id, the neutral tone and the text.
    const row = screen.getByRole('status')
    expect(row.dataset.testid).toBe('news')
    expect(row.dataset.tone).toBe('neutral')
    expect(row.textContent).toBe('Another Device changed this.')
  })

  it('draws a default mark for alert and warning tones only', () => {
    // Each tone renders without its own icon.
    const { container, rerender } = render(
      <ViewerNotice tone="alert">Failed.</ViewerNotice>,
    )
    const mark = () => container.querySelector('[aria-hidden]')

    // Alert and warning draw a mark; neutral and brand draw none.
    expect(mark()?.querySelector('svg')).toBeTruthy()
    rerender(<ViewerNotice tone="warning">Careful.</ViewerNotice>)
    expect(mark()?.querySelector('svg')).toBeTruthy()
    rerender(<ViewerNotice tone="neutral">News.</ViewerNotice>)
    expect(mark()?.querySelector('svg')).toBeNull()
    rerender(<ViewerNotice tone="brand">Driving.</ViewerNotice>)
    expect(mark()?.querySelector('svg')).toBeNull()
  })

  it('prefers its own icon and hides it from assistive tech', () => {
    // An alert with its own icon replaces the default mark.
    const { container } = render(
      <ViewerNotice tone="alert" icon={<LuTrash2 data-testid="own-icon" />}>
        Remove this?
      </ViewerNotice>,
    )

    // Only the given icon draws, inside the hidden mark.
    const icon = screen.getByTestId('own-icon')
    expect(icon.closest('[aria-hidden]')).toBeTruthy()
    expect(container.querySelectorAll('svg')).toHaveLength(1)
  })

  it('places presses after the text in a wrapping group', () => {
    // A notice with a press calls its handler.
    const onDismiss = vi.fn()
    render(
      <ViewerNotice
        testId="err"
        role="alert"
        tone="alert"
        actions={
          <button type="button" onClick={onDismiss}>
            Dismiss
          </button>
        }
      >
        Could not save.
      </ViewerNotice>,
    )

    // The press follows the text in a group that wraps under it.
    const row = screen.getByTestId('err')
    const press = screen.getByRole('button', { name: 'Dismiss' })
    const group = press.parentElement!
    expect(group.parentElement).toBe(row)
    expect(row.lastElementChild).toBe(group)
    expect(row.className).toContain('flex-wrap')
    expect(group.className).toContain('flex-wrap')
    fireEvent.click(press)
    expect(onDismiss).toHaveBeenCalledTimes(1)
  })

  it('omits the press group without actions', () => {
    // A notice without presses has only its mark and text.
    render(<ViewerNotice testId="bare">Stopped.</ViewerNotice>)
    expect(screen.getByTestId('bare').children).toHaveLength(2)
  })
})

describe('ViewerSectionHeading', () => {
  afterEach(() => {
    cleanup()
  })

  it('heads a section with its icon, label and count', () => {
    // A heading with a count names the section and its length.
    render(
      <ViewerSectionHeading icon={<LuTrash2 />} count={3}>
        Capabilities
      </ViewerSectionHeading>,
    )

    // The heading is ruled and inset as the bar by default.
    const heading = screen.getByRole('heading', { name: /Capabilities/ })
    expect(heading.tagName).toBe('H3')
    expect(heading.textContent).toBe('Capabilities3')
    expect(heading.className).toContain('border-t')
    expect(heading.className).toContain('viewer-inset-x')
    expect(heading.querySelector('[aria-hidden] svg')).toBeTruthy()
  })

  it('drops the rule and takes the table inset when asked', () => {
    // A table's heading aligns with the header cells below it.
    render(
      <ViewerSectionHeading ruled={false} inset="table">
        Mounted folders
      </ViewerSectionHeading>,
    )

    // The heading has no rule, no count and the table inset.
    const heading = screen.getByRole('heading', { name: 'Mounted folders' })
    expect(heading.className).not.toContain('border-t')
    expect(heading.className).not.toContain('viewer-inset-x')
    expect(heading.className).toContain('px-3.5')
    expect(heading.querySelector('svg')).toBeNull()
  })

  it('lines up with an uninset page column when asked', () => {
    // A page section's heading starts on the page column's edge.
    render(<ViewerSectionHeading inset="none">Usage</ViewerSectionHeading>)

    // The heading keeps its rule but takes neither inset.
    const heading = screen.getByRole('heading', { name: 'Usage' })
    expect(heading.className).toContain('border-t')
    expect(heading.className).not.toContain('viewer-inset-x')
    expect(heading.className).not.toContain('px-3.5')
  })
})
