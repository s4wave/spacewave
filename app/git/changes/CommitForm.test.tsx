import { afterEach, describe, expect, it, vi } from 'vitest'
import {
  cleanup,
  fireEvent,
  render,
  screen,
  waitFor,
} from '@testing-library/react'

import { StateNamespaceProvider } from '@s4wave/web/state/persist.js'

import { CommitForm } from './CommitForm.js'

function renderForm(stagedCount: number, unstagedPaths: string[]) {
  const handle = {
    stageFiles: vi.fn(() => Promise.resolve()),
    commitFiles: vi.fn(() => Promise.resolve({ branchRef: 'main' })),
    onCommitted: vi.fn(),
  }
  render(
    <StateNamespaceProvider namespace={['test']}>
      <CommitForm
        handle={handle as never}
        stagedCount={stagedCount}
        unstagedPaths={unstagedPaths}
        onCommitted={handle.onCommitted}
      />
    </StateNamespaceProvider>,
  )
  return handle
}

const type = (label: string, value: string) =>
  fireEvent.change(screen.getByLabelText(label), { target: { value } })

describe('CommitForm', () => {
  afterEach(cleanup)

  it('commits the staged files and remembers the author', async () => {
    // The commit waits for a message, a name and an email.
    const handle = renderForm(2, ['later.md'])
    const button = screen.getByRole<HTMLButtonElement>('button', {
      name: 'Commit 2 files',
    })
    type('Commit message', 'Add tomato soup')
    expect(button.disabled).toBe(true)
    type('Author name', 'Ana')
    type('Author email', 'ana@example.com')
    expect(button.disabled).toBe(false)
    fireEvent.click(button)

    // Only what is staged is committed, and the author is not asked again.
    await waitFor(() => expect(screen.getByText('as Ana')).toBeTruthy())
    expect(handle.stageFiles).not.toHaveBeenCalled()
    expect(handle.commitFiles).toHaveBeenCalledWith({
      message: 'Add tomato soup',
      authorName: 'Ana',
      authorEmail: 'ana@example.com',
    })
    expect(handle.onCommitted).toHaveBeenCalledOnce()
    expect(screen.queryByLabelText('Author email')).toBeNull()
  })

  it('stages every changed file first when none is staged', async () => {
    const handle = renderForm(0, ['a.md', 'b.md'])
    type('Commit message', 'Both')
    type('Author name', 'Ana')
    type('Author email', 'ana@example.com')
    fireEvent.click(screen.getByRole('button', { name: 'Commit all 2 files' }))
    await waitFor(() => expect(handle.commitFiles).toHaveBeenCalled())
    expect(handle.stageFiles).toHaveBeenCalledWith(['a.md', 'b.md'])
  })
})
