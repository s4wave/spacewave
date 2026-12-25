import { afterEach, describe, expect, it, vi } from 'vitest'
import { cleanup, fireEvent, render, screen } from '@testing-library/react'

import { FileStatusCode } from '@s4wave/sdk/git/worktree.pb.js'

import { ChangesView } from './changes/ChangesView.js'
import { StatusSection } from './changes/StatusSection.js'
import { GitViewerCenteredState, GitViewerFailure } from './GitViewerShell.js'
import { ViewModeSelector } from './layout/ViewModeSelector.js'
import { RefSelector } from './refs/RefSelector.js'
import { SelectedRefBar } from './refs/SelectedRefBar.js'

const mockToastError = vi.hoisted(() => vi.fn())

vi.mock('@s4wave/web/ui/toast.js', () => ({
  toast: { error: mockToastError },
}))

afterEach(() => {
  cleanup()
  vi.clearAllMocks()
})

// noSources are the trees of a worktree whose files no test opens.
const noFiles = { value: null, loading: false, error: null, retry: () => {} }
const noSources = { committed: noFiles, workdir: noFiles }

describe('GitViewerFailure', () => {
  it('draws a failure as an alert notice with Retry', () => {
    // Render a failed read with a retry.
    const retry = vi.fn()
    render(
      <GitViewerFailure
        testId="git-repo-error"
        text="Couldn't open this repository: object not found"
        retry={retry}
      />,
    )

    // The notice is an alert row, and Retry reads again.
    const notice = screen.getByTestId('git-repo-error')
    expect(notice.getAttribute('role')).toBe('alert')
    expect(notice.getAttribute('data-tone')).toBe('alert')
    expect(notice.textContent).toContain(
      "Couldn't open this repository: object not found",
    )
    fireEvent.click(screen.getByRole('button', { name: 'Retry' }))
    expect(retry).toHaveBeenCalledTimes(1)
  })

  it('offers no Retry without one', () => {
    render(<GitViewerFailure text="Couldn't load these files." />)
    expect(screen.queryByRole('button', { name: 'Retry' })).toBeNull()
  })
})

describe('GitViewerCenteredState', () => {
  it('lets a long object key break anywhere', () => {
    render(
      <GitViewerCenteredState
        title="No commits yet"
        subtitle="repos/a-very-long-repository-key-without-any-break-points"
        detail="Clone this repository, then push a branch to see its files here."
      />,
    )
    const key = screen.getByText(
      'repos/a-very-long-repository-key-without-any-break-points',
    )
    expect(key.className).toContain('break-all')
  })
})

describe('SelectedRefBar', () => {
  it('words the loading state plainly', () => {
    render(<SelectedRefBar lastCommit={undefined} loading error={null} />)
    expect(screen.getByText('Loading the latest commit…')).toBeTruthy()
  })

  it('reports a failed read with its words and Retry', () => {
    // Render the bar after its read failed.
    const retry = vi.fn()
    render(
      <SelectedRefBar
        lastCommit={undefined}
        loading={false}
        error={new Error('ref not found')}
        onRetry={retry}
      />,
    )

    // The notice leads plainly, keeps the error's words and retries.
    expect(screen.getByRole('alert').textContent).toContain(
      "Couldn't load the latest commit: ref not found",
    )
    expect(screen.queryByText('Failed to load commit info')).toBeNull()
    fireEvent.click(screen.getByRole('button', { name: 'Retry' }))
    expect(retry).toHaveBeenCalledTimes(1)
  })

  it('names its presses', () => {
    render(
      <SelectedRefBar
        lastCommit={{
          hash: '0123456789abcdef',
          message: 'first commit',
          authorName: 'Alice',
        }}
        loading={false}
        error={null}
        onClickTree={vi.fn()}
        onClickLog={vi.fn()}
      />,
    )
    expect(screen.getByText('0123456')).toBeTruthy()
    expect(screen.getByRole('button', { name: 'Browse files' })).toBeTruthy()
    expect(screen.getByRole('button', { name: 'Show history' })).toBeTruthy()
  })
})

describe('ViewModeSelector', () => {
  it('words the tabs plainly and marks the shown one pressed', () => {
    // Render the worktree's tabs with the working files shown.
    const onModeChange = vi.fn()
    render(
      <ViewModeSelector
        mode="workdir"
        onModeChange={onModeChange}
        hasReadme={false}
        availableModes={['files', 'workdir', 'changes', 'readme', 'log']}
      />,
    )

    // Working files and History replace Workdir and Log, and README is hidden.
    const workdir = screen.getByRole('button', { name: 'Working files' })
    expect(workdir.getAttribute('aria-pressed')).toBe('true')
    expect(
      screen
        .getByRole('button', { name: 'Files' })
        .getAttribute('aria-pressed'),
    ).toBe('false')
    expect(screen.queryByRole('button', { name: 'Workdir' })).toBeNull()
    expect(screen.queryByRole('button', { name: 'README' })).toBeNull()
    fireEvent.click(screen.getByRole('button', { name: 'History' }))
    expect(onModeChange).toHaveBeenCalledWith('log')
  })
})

describe('RefSelector', () => {
  it('says No branch rather than HEAD when there is no ref', () => {
    render(
      <RefSelector
        effectiveRef={null}
        refsResponse={null}
        loading={false}
        onRefSelect={vi.fn()}
      />,
    )
    expect(
      screen.getByRole('button', { name: 'Branch or tag: No branch' }),
    ).toBeTruthy()
    expect(screen.queryByText('HEAD')).toBeNull()
  })
})

describe('StatusSection', () => {
  it('heads the section with its count and words each letter', () => {
    // Render one modified file.
    render(
      <StatusSection
        title="Not staged"
        entries={[
          { filePath: 'src/main.go', worktreeStatus: FileStatusCode.MODIFIED },
        ]}
        statusField="worktree"
        sources={noSources}
        actionLabel="Stage"
        onAction={vi.fn()}
      />,
    )

    // The heading is a section heading whose press collapses the list.
    const heading = screen.getByRole('heading', { level: 3 })
    expect(heading.textContent).toBe('Not staged1')
    const toggle = screen.getByRole('button', { name: /Not staged/ })
    expect(toggle.getAttribute('aria-expanded')).toBe('true')
    expect(screen.getByLabelText('Modified').textContent).toBe('M')
    fireEvent.click(toggle)
    expect(toggle.getAttribute('aria-expanded')).toBe('false')
    expect(screen.queryByText('src/main.go')).toBeNull()
  })
})

describe('ChangesView', () => {
  it('words the sections and empty state plainly', () => {
    // An empty worktree says there is nothing to commit.
    const handle = { stageFiles: vi.fn(), unstageFiles: vi.fn() }
    const view = render(
      <ChangesView entries={[]} handle={handle as never} sources={noSources} />,
    )
    expect(screen.getByText('No changes since the last commit.')).toBeTruthy()
    view.unmount()

    // A staged file, a changed file and a new file each take a section.
    render(
      <ChangesView
        entries={[
          { filePath: 'a.txt', stagingStatus: FileStatusCode.ADDED },
          { filePath: 'b.txt', worktreeStatus: FileStatusCode.MODIFIED },
          { filePath: 'c.txt', worktreeStatus: FileStatusCode.UNTRACKED },
        ]}
        handle={handle as never}
        sources={noSources}
      />,
    )
    expect(screen.getByText('Staged for commit')).toBeTruthy()
    expect(screen.getByText('Not staged')).toBeTruthy()
    expect(screen.getByText('New files')).toBeTruthy()
    expect(screen.queryByText(/Untracked Files/)).toBeNull()
  })

  it('reports a failed stage in a toast with the error words', async () => {
    // Render a changed file whose stage fails.
    const handle = {
      stageFiles: vi.fn().mockRejectedValue(new Error('index locked')),
      unstageFiles: vi.fn(),
    }
    render(
      <ChangesView
        entries={[
          { filePath: 'b.txt', worktreeStatus: FileStatusCode.MODIFIED },
        ]}
        handle={handle as never}
        sources={noSources}
      />,
    )

    // Stage the file and wait for the failure toast.
    fireEvent.click(screen.getByRole('button', { name: 'Stage b.txt' }))
    await vi.waitFor(() => {
      expect(mockToastError).toHaveBeenCalledWith(
        "Couldn't stage the file: index locked",
      )
    })
  })
})
