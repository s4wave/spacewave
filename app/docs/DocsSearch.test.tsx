import { afterEach, describe, expect, it } from 'vitest'
import { cleanup, render, screen } from '@testing-library/react'
import userEvent from '@testing-library/user-event'

import type { DocPage } from './types.js'
import { DocsSearch } from './DocsSearch.js'

const docs: DocPage[] = [
  {
    slug: 'cli-reference',
    url: '/docs/developers/cli/cli-reference',
    title: 'CLI Reference',
    site: 'developers',
    section: 'cli',
    order: 1,
    summary: 'Reference the command tree.',
    body: 'The auth backup command writes a recovery key.',
    filename: '01-cli-reference.md',
  },
  {
    slug: 'backup-and-recovery',
    url: '/docs/self-hosters/storage/backup-and-recovery',
    title: 'Backup and Recovery',
    site: 'self-hosters',
    section: 'storage',
    order: 2,
    summary: 'Recovery paths for stored data.',
    body: 'Keep the recovery material somewhere safe.',
    filename: '02-backup-and-recovery.md',
  },
]

describe('DocsSearch', () => {
  afterEach(() => {
    cleanup()
  })

  it('ranks a title match above a body-only match through the search input', async () => {
    const user = userEvent.setup()
    render(<DocsSearch docs={docs} onSelect={() => {}} />)

    await user.type(screen.getByPlaceholderText('Search docs…'), 'backup')

    const results = screen.getAllByRole('option')
    expect(results.map((r) => r.textContent)).toEqual([
      'Backup and RecoveryRecovery paths for stored data.',
      'CLI ReferenceReference the command tree.',
    ])
  })

  it('picks the pointed result from the keyboard and closes', async () => {
    const user = userEvent.setup()
    let selected: DocPage | undefined
    render(<DocsSearch docs={docs} onSelect={(doc) => (selected = doc)} />)

    const field = screen.getByPlaceholderText('Search docs…')
    await user.type(field, 'backup')
    await user.keyboard('{ArrowDown}{Enter}')

    expect(selected?.title).toBe('CLI Reference')
    expect(field).toHaveProperty('value', '')
    expect(screen.queryByRole('option')).toBeNull()
  })

  it('picks a result with the pointer', async () => {
    const user = userEvent.setup()
    let selected: DocPage | undefined
    render(<DocsSearch docs={docs} onSelect={(doc) => (selected = doc)} />)

    await user.type(screen.getByPlaceholderText('Search docs…'), 'backup')
    await user.click(screen.getByRole('option', { name: /CLI Reference/ }))

    expect(selected?.title).toBe('CLI Reference')
  })

  it('clears the query when focus leaves the field', async () => {
    const user = userEvent.setup()
    render(<DocsSearch docs={docs} onSelect={() => {}} />)

    const field = screen.getByPlaceholderText('Search docs…')
    await user.type(field, 'nothing like this')
    expect(screen.getByRole('status').textContent).toContain('No results found')
    await user.click(document.body)

    expect(field).toHaveProperty('value', '')
    expect(screen.queryByRole('status')).toBeNull()
  })
})
