import { afterEach, describe, expect, it, vi } from 'vitest'
import {
  cleanup,
  fireEvent,
  render,
  screen,
  waitFor,
} from '@testing-library/react'

import type { Resource } from '@aptre/bldr-sdk/hooks/useResource.js'
import type { FSHandle } from '@s4wave/sdk/unixfs/handle.js'
import { FileStatusCode } from '@s4wave/sdk/git/worktree.pb.js'

import { FileChange } from './FileChange.js'

vi.mock('../commits/GitDiffPatch.js', () => ({
  GitFileDiff: ({ before, after }: { before: string; after: string }) => (
    <div data-testid="diff">{before + '=>' + after}</div>
  ),
}))

// tree is a root that holds the given files and refuses any other path.
function tree(files: Record<string, string>): Resource<FSHandle> {
  const root = {
    lookupPath: vi.fn((path: string) =>
      path in files
        ? Promise.resolve({
            handle: {
              readAt: () =>
                Promise.resolve({
                  data: new TextEncoder().encode(files[path]),
                  eof: true,
                }),
              release: () => {},
            },
          })
        : Promise.reject(new Error('no such file')),
    ),
  }
  return {
    value: root as unknown as FSHandle,
    loading: false,
    error: null,
    retry: () => {},
  }
}

describe('FileChange', () => {
  afterEach(cleanup)

  it.each([
    [FileStatusCode.MODIFIED, { a: 'old' }, { a: 'new' }, 'old=>new'],
    // A side that never held the file is empty, not an error.
    [FileStatusCode.UNTRACKED, {}, { a: 'new' }, '=>new'],
    [FileStatusCode.DELETED, { a: 'old' }, {}, 'old=>'],
  ])('compares a file with status %i', async (code, before, after, want) => {
    render(
      <FileChange
        path="a"
        code={code}
        committed={tree(before as Record<string, string>)}
        workdir={tree(after as Record<string, string>)}
      />,
    )
    await waitFor(() =>
      expect(screen.getByTestId('diff').textContent).toBe(want),
    )
  })

  it('says when a file cannot be compared and still opens it', async () => {
    const onOpen = vi.fn()
    render(
      <FileChange
        path="a"
        code={FileStatusCode.UNTRACKED}
        committed={tree({})}
        workdir={tree({ a: 'PNG\0' })}
        onOpen={onOpen}
      />,
    )
    await waitFor(() => expect(screen.getByText(/not text/)).toBeTruthy())
    fireEvent.click(screen.getByRole('button', { name: 'Open file' }))
    expect(onOpen).toHaveBeenCalledOnce()
  })
})
