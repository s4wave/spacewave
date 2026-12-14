import { useCallback, useMemo } from 'react'
import type { StatusEntry } from '@s4wave/sdk/git/worktree.pb.js'
import { FileStatusCode } from '@s4wave/sdk/git/worktree.pb.js'
import type { GitWorktreeHandle } from '@s4wave/sdk/git/worktree.js'
import { toast } from '@s4wave/web/ui/toast.js'

import { gitErrorText } from '../git-copy.js'
import { StatusSection } from './StatusSection.js'

// ChangesViewProps are props for the ChangesView component.
export interface ChangesViewProps {
  entries: StatusEntry[]
  handle: GitWorktreeHandle
  onFileClick?: (path: string) => void
  onRefresh?: () => void
}

// ChangesView renders a magit-style view of staged, unstaged, and new files.
// A stage or unstage that fails says so in a toast with the error's words.
export function ChangesView({
  entries,
  handle,
  onFileClick,
  onRefresh,
}: ChangesViewProps) {
  const staged = useMemo(
    () =>
      entries.filter(
        (e) =>
          e.stagingStatus !== undefined &&
          e.stagingStatus !== FileStatusCode.UNMODIFIED &&
          e.stagingStatus !== FileStatusCode.UNTRACKED,
      ),
    [entries],
  )

  const unstaged = useMemo(
    () =>
      entries.filter(
        (e) =>
          e.worktreeStatus !== undefined &&
          e.worktreeStatus !== FileStatusCode.UNMODIFIED &&
          e.worktreeStatus !== FileStatusCode.UNTRACKED,
      ),
    [entries],
  )

  const untracked = useMemo(
    () =>
      entries.filter(
        (e) =>
          e.worktreeStatus === FileStatusCode.UNTRACKED ||
          e.stagingStatus === FileStatusCode.UNTRACKED,
      ),
    [entries],
  )

  const handleStage = useCallback(
    (paths: string[]) => {
      handle.stageFiles(paths).then(
        () => onRefresh?.(),
        (err: unknown) => toast.error(gitErrorText('stage', err)),
      )
    },
    [handle, onRefresh],
  )

  const handleUnstage = useCallback(
    (paths: string[]) => {
      handle.unstageFiles(paths).then(
        () => onRefresh?.(),
        (err: unknown) => toast.error(gitErrorText('unstage', err)),
      )
    },
    [handle, onRefresh],
  )

  if (entries.length === 0) {
    return (
      <div className="flex h-full items-center justify-center px-4 text-center">
        <span className="text-foreground-alt text-xs">
          No changes since the last commit.
        </span>
      </div>
    )
  }

  return (
    <div className="overflow-auto">
      <StatusSection
        title="Staged for commit"
        entries={staged}
        statusField="staging"
        actionLabel="Unstage"
        onAction={handleUnstage}
        onFileClick={onFileClick}
      />
      <StatusSection
        title="Not staged"
        entries={unstaged}
        statusField="worktree"
        actionLabel="Stage"
        onAction={handleStage}
        onFileClick={onFileClick}
      />
      <StatusSection
        title="New files"
        entries={untracked}
        statusField="worktree"
        actionLabel="Stage"
        onAction={handleStage}
        onFileClick={onFileClick}
      />
    </div>
  )
}
