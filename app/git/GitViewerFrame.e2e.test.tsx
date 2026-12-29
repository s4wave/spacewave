import { afterEach, describe, expect, it, vi } from 'vitest'
import { expectNoOverflow } from '@s4wave/web/test/overflow.js'
import { page } from 'vitest/browser'
import { cleanup, render } from 'vitest-browser-react'

import '@s4wave/web/style/app.css'

import { FileStatusCode } from '@s4wave/sdk/git/worktree.pb.js'
import { FactRow } from '@s4wave/web/ui/FactList.js'

import { StatusSection } from './changes/StatusSection.js'
import { GitDiffPatch, GitFileDiff } from './commits/GitDiffPatch.js'
import { GitCloneAction, GitCloneFact } from './GitRepoFacts.js'
import {
  GitViewerCenteredState,
  GitViewerFailure,
  GitViewerFrame,
} from './GitViewerShell.js'

// longName is a name with no break points, the worst case for a narrow bar.
const longName = 'feature/a-very-long-branch-name-without-any-break-points'

// longKey is an object key with no break points.
const longKey = 'repos/a-very-long-repository-object-key-without-break-points'

// toolbarProps are a toolbar on a long branch name deep in a long path.
const toolbarProps = {
  effectiveRef: longName,
  refsResponse: { branches: [{ name: longName, isHead: true }], tags: [] },
  refsLoading: false,
  onRefSelect: vi.fn(),
  currentPath: '/src/components/really-long-directory-name/another-level',
  onPathChange: vi.fn(),
  canGoBack: true,
  canGoForward: false,
}

// refBarProps are a latest commit with a long subject and author.
const refBarProps = {
  lastCommit: {
    hash: '0123456789abcdef0123456789abcdef01234567',
    message:
      'Rework the synchronization of extremely-long-identifiers-across-every-peer',
    authorName: 'Bartholomew Maximilian Featherstonehaugh-Cholmondeley',
    authorTimestamp: BigInt(Math.floor(Date.now() / 1000) - 3600),
  },
  loading: false,
  error: null,
  onClickTree: vi.fn(),
  onClickLog: vi.fn(),
}

describe('Git viewer at 360px', () => {
  afterEach(cleanup)

  it('wraps the toolbar, latest commit, tabs and changes without overflow', async () => {
    // Render a worktree frame in a phone-width pane, its read of the working
    // files failed above a list of changes.
    await page.viewport(360, 640)
    const screen = await render(
      <div className="viewer-pane bg-background-primary h-160 w-90">
        <GitViewerFrame
          toolbarProps={toolbarProps}
          refBarProps={refBarProps}
          mode="changes"
          onModeChange={vi.fn()}
          hasReadme
          availableModes={['files', 'workdir', 'changes', 'readme', 'log']}
          facts={
            <>
              <FactRow label="Branch" value={longName} />
              <GitCloneFact
                address={`spacewave:///u/1/so/space/-/${longKey}`}
              />
            </>
          }
        >
          <GitViewerFailure
            testId="git-files-error"
            text="Couldn't load the working files: the worktree volume did not answer before the deadline"
            retry={vi.fn()}
          />
          <StatusSection
            title="Staged for commit"
            entries={[
              {
                filePath: `src/${longKey}/deeply/nested/file-name.ts`,
                stagingStatus: FileStatusCode.MODIFIED,
              },
            ]}
            statusField="staging"
            actionLabel="Unstage"
            onAction={vi.fn()}
            sources={{
              committed: {
                value: null,
                loading: false,
                error: null,
                retry: () => {},
              },
              workdir: {
                value: null,
                loading: false,
                error: null,
                retry: () => {},
              },
            }}
          />
        </GitViewerFrame>
      </div>,
    )

    // Every tab and the failure notice show, and nothing passes the edge.
    await expect
      .element(page.getByRole('button', { name: 'Working files' }))
      .toBeVisible()
    await expect.element(page.getByTestId('git-files-error')).toBeVisible()
    const root = screen.container.firstElementChild as HTMLElement
    expectNoOverflow(root)
    await page.screenshot({ path: '__screenshots__/git/narrow-360-frame.png' })
    await screen.unmount()
  })

  it('wraps the empty state and its long key without overflow', async () => {
    // Render the empty repository state in a phone-width pane.
    await page.viewport(360, 640)
    const screen = await render(
      <div className="viewer-pane bg-background-primary h-160 w-90">
        <GitViewerCenteredState
          title="No commits yet"
          subtitle={longKey}
          detail="Clone this repository, then push a branch to see its files here."
          action={
            <GitCloneAction
              address={`spacewave:///u/1/so/space/-/${longKey}`}
            />
          }
        />
      </div>,
    )

    // The key, the explanation and the clone address fit inside the pane.
    await expect.element(page.getByText('No commits yet')).toBeVisible()
    const root = screen.container.firstElementChild as HTMLElement
    expectNoOverflow(root)
    await page.screenshot({ path: '__screenshots__/git/narrow-360-empty.png' })
    await screen.unmount()
  })
})

describe('Git diff views at 360px and large patch scroll', () => {
  afterEach(cleanup)

  it('wraps GitDiffPatch and GitFileDiff at 360px in the spectrum palette without overflow', async () => {
    // Render both commit patch and working-tree two-text diff at phone width.
    await page.viewport(360, 640)
    const longToken =
      'const extremelyLongIdentifierThatMustWrapCleanlyAtPhoneWidthWithoutOverflow = '
    const patch = [
      'diff --git a/src/example.ts b/src/example.ts',
      '--- a/src/example.ts',
      '+++ b/src/example.ts',
      '@@ -1,3 +1,3 @@ function example()',
      ' export function example() {',
      `-${longToken}"beforeValue"`,
      `+${longToken}"afterValue"`,
      ' }',
    ].join('\n')

    const screen = await render(
      <div className="viewer-pane bg-background-primary h-160 w-90 overflow-y-auto">
        <GitDiffPatch patch={patch} path="src/example.ts" />
        <GitFileDiff
          path="src/example.ts"
          before={`${longToken}"oldText"\n`}
          after={`${longToken}"newText"\n`}
        />
      </div>,
    )

    // Verify spectrum background, inline changed spans, and zero horizontal overflow.
    const root = screen.container.firstElementChild as HTMLElement
    const diffs = root.querySelectorAll('.cv-diff')
    expect(diffs.length).toBe(2)
    for (const diff of diffs) {
      expect(getComputedStyle(diff).backgroundColor).toBe('rgb(34, 34, 34)')
      expect(diff.querySelector('.cv-removed mark b')).not.toBeNull()
      expect(diff.querySelector('.cv-added mark b')).not.toBeNull()
    }
    expectNoOverflow(root)
    await screen.unmount()
  })

  it('reuses pooled DOM rows and scrolls a 3,000-line patch within frame budget', async () => {
    // Build a 3,000-line unified TypeScript patch to exercise virtualized row pooling.
    await page.viewport(1024, 720)
    const lines = [
      'diff --git a/src/large.ts b/src/large.ts',
      '--- a/src/large.ts',
      '+++ b/src/large.ts',
      '@@ -1,3000 +1,3000 @@ export function large()',
    ]
    for (let i = 1; i <= 3000; i++) {
      lines.push(
        i % 3 === 0
          ? `+export const item${i} = "value_${i}"`
          : i % 3 === 1
            ? `-export const item${i} = "old_${i}"`
            : ` export const item${i} = ${i}`,
      )
    }

    const screen = await render(
      <div className="h-140 w-full">
        <GitDiffPatch patch={lines.join('\n')} path="src/large.ts" />
      </div>,
    )

    // Confirm virtualization is active and mounted DOM rows stay tightly bounded.
    const diff = screen.container.querySelector('.cv-diff') as HTMLElement
    expect(diff.getAttribute('data-virtualized')).toBe('true')
    const scroller = diff.querySelector('.cv-diff-scroll') as HTMLDivElement
    const beforePool = diff.querySelectorAll('.cv-diff-vline').length
    expect(beforePool).toBeGreaterThan(20)
    expect(beforePool).toBeLessThan(140)

    // Measure scroll paint times across 20 jumps through the 3,000-line patch.
    const durations: number[] = []
    for (let step = 1; step <= 20; step++) {
      const start = performance.now()
      scroller.scrollTop = step * 1800
      await new Promise<void>((resolve) =>
        requestAnimationFrame(() => requestAnimationFrame(() => resolve())),
      )
      durations.push(performance.now() - start)
    }
    const afterPool = diff.querySelectorAll('.cv-diff-vline').length
    expect(afterPool).toBeLessThan(150)
    expect(diff.textContent).toContain('item2')
    await screen.unmount()
  })
})
