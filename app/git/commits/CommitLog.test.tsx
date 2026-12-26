import { afterEach, describe, expect, it, vi } from 'vitest'
import { cleanup, fireEvent, render, screen } from '@testing-library/react'

import type { GitRepoHandle } from '@s4wave/sdk/git/repo.js'

import { CommitLog } from './CommitLog.js'

// rye is the one commit that changed breads/rye.md.
const rye = {
  hash: 'a'.repeat(40),
  message: 'Rest the rye longer',
  authorName: 'Ana',
  authorTimestamp: 1n,
}

describe('CommitLog', () => {
  afterEach(cleanup)

  function renderLog(log: ReturnType<typeof vi.fn>, path?: string) {
    const onShowAll = vi.fn()
    render(
      <CommitLog
        handle={{ log } as unknown as GitRepoHandle}
        refName="main"
        path={path}
        onShowAll={onShowAll}
      />,
    )
    return onShowAll
  }

  it('lists the commits of one file on every page and leads back', async () => {
    const log = vi.fn().mockResolvedValue({ commits: [rye], hasMore: true })
    const onShowAll = renderLog(log, 'breads/rye.md')

    expect(await screen.findByText('Rest the rye longer')).toBeDefined()
    expect(screen.getByText('breads/rye.md')).toBeDefined()
    expect(log).toHaveBeenLastCalledWith(
      'main',
      0,
      20,
      expect.anything(),
      'breads/rye.md',
    )
    log.mockResolvedValueOnce({ commits: [], hasMore: false })
    fireEvent.click(screen.getByText('Show older commits'))
    expect(log).toHaveBeenLastCalledWith(
      'main',
      1,
      20,
      undefined,
      'breads/rye.md',
    )
    fireEvent.click(screen.getByRole('button', { name: 'Show all commits' }))
    expect(onShowAll).toHaveBeenCalledOnce()
  })

  it('says when no commit changed the file', async () => {
    renderLog(vi.fn().mockResolvedValue({ commits: [] }), 'new.md')
    expect(
      await screen.findByText('No commit on this branch has changed it.'),
    ).toBeDefined()
  })

  it('names no file for the whole branch', async () => {
    renderLog(vi.fn().mockResolvedValue({ commits: [rye] }))
    expect(await screen.findByText('Rest the rye longer')).toBeDefined()
    expect(
      screen.queryByRole('button', { name: 'Show all commits' }),
    ).toBeNull()
  })
})
