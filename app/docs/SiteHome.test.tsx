import { cleanup, fireEvent, render, screen } from '@testing-library/react'
import { afterEach, describe, expect, it, vi } from 'vitest'

import { SiteHome } from './SiteHome.js'
import type { DocSection } from './types.js'

const navigate = vi.fn()

vi.mock('@s4wave/web/router/router-context.js', () => ({
  useNavigate: () => navigate,
}))

// section builds a section holding one page, or none.
function section(site: string, id: string, hasPage = true): DocSection {
  return {
    id,
    site,
    label: `Section ${id}`,
    pages: hasPage
      ? [{ title: `Page ${id}`, url: `/docs/${site}/${id}/first` }]
      : [],
  } as DocSection
}

describe('SiteHome', () => {
  afterEach(() => {
    cleanup()
    navigate.mockReset()
  })

  it('keeps lists and headings outside the card buttons', () => {
    const { container } = render(
      <SiteHome siteId="users" sections={[section('users', 'one')]} />,
    )
    expect(container.querySelector('button :is(ul, p, h2, h3)')).toBeNull()

    fireEvent.click(screen.getByRole('button', { name: 'Section one' }))
    expect(navigate).toHaveBeenCalledWith({ path: '/docs/users/one/first' })
  })

  it('heads section cards one level below what is above them', () => {
    const { unmount } = render(
      <SiteHome siteId="users" sections={[section('users', 'one')]} />,
    )
    expect(
      screen.getByRole('heading', { level: 3, name: 'Section one' }),
    ).toBeTruthy()
    unmount()

    render(<SiteHome siteId="other" sections={[section('other', 'one')]} />)
    expect(
      screen.getByRole('heading', { level: 2, name: 'Section one' }),
    ).toBeTruthy()
  })

  it('offers no press for a section without pages', () => {
    render(
      <SiteHome siteId="users" sections={[section('users', 'none', false)]} />,
    )
    expect(screen.queryByRole('button', { name: 'Section none' })).toBeNull()
  })
})
