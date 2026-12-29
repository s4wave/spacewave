import { afterEach, describe, expect, it, vi } from 'vitest'
import { cleanup, render, screen, waitFor } from '@testing-library/react'

import { CommitDetail } from './CommitDetail.js'

describe('CommitDetail', () => {
  afterEach(() => {
    cleanup()
    vi.clearAllMocks()
  })

  it('loads and renders the commit patch diff', async () => {
    // Provide a single-file commit whose diff replaces one Markdown line.
    const handle = {
      getCommit: vi.fn().mockResolvedValue({
        hash: 'abc1234567890',
        message: 'add file\n\nbody',
        authorName: 'Alice',
        authorEmail: 'alice@example.com',
        authorTimestamp: 1_700_000_000n,
        parentHashes: ['parent1234567890'],
      }),
      getDiffStat: vi.fn().mockResolvedValue({
        files: [{ path: 'README.md', additions: 2, deletions: 1 }],
      }),
      getDiffPatch: vi.fn().mockResolvedValue({
        patch: [
          'diff --git a/README.md b/README.md',
          '--- a/README.md',
          '+++ b/README.md',
          '@@ -1 +1 @@',
          '-old',
          '+new',
        ].join('\n'),
      }),
    }

    const { container } = render(
      <CommitDetail handle={handle as never} commitHash="abc1234567890" />,
    )

    // Verify the commit metadata and rendered DiffView rows appear.
    await waitFor(() => {
      expect(handle.getDiffPatch).toHaveBeenCalledWith('abc1234567890')
    })

    expect(await screen.findByText('add file')).toBeTruthy()
    expect(screen.getByText('README.md')).toBeTruthy()
    const diff = container.querySelector('.cv-diff')
    expect(diff).not.toBeNull()
    expect(diff?.querySelector('.cv-removed')?.textContent).toContain('old')
    expect(diff?.querySelector('.cv-added')?.textContent).toContain('new')
  })

  it('shows when the commit patch is truncated', async () => {
    // Provide a truncated patch where only README.md arrived inside the limit.
    const handle = {
      getCommit: vi.fn().mockResolvedValue({
        hash: 'abc1234567890',
        message: 'large change',
        authorName: 'Alice',
        authorTimestamp: 1_700_000_000n,
      }),
      getDiffStat: vi.fn().mockResolvedValue({
        files: [
          { path: 'README.md', additions: 2, deletions: 1 },
          { path: 'large.bin', additions: 1000, deletions: 0 },
        ],
      }),
      getDiffPatch: vi.fn().mockResolvedValue({
        patch: [
          'diff --git a/README.md b/README.md',
          '--- a/README.md',
          '+++ b/README.md',
          '@@ -1 +1 @@',
          '-old',
          '+new',
        ].join('\n'),
        truncated: true,
        totalBytes: 1_048_576n,
        limitBytes: 524_288,
      }),
    }

    render(<CommitDetail handle={handle as never} commitHash="abc1234567890" />)

    // Verify the truncation banner appears and unincluded files stay hidden.
    await waitFor(() => {
      expect(handle.getDiffPatch).toHaveBeenCalledWith('abc1234567890')
    })

    expect(
      await screen.findByText(/Showing the first 512.0 KiB of 1.0 MiB/),
    ).toBeTruthy()
    expect(screen.getByText('README.md')).toBeTruthy()
    expect(screen.queryByText('large.bin')).toBeNull()
  })
})
