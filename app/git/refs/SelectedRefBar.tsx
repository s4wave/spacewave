import { LuFolder, LuHistory } from 'react-icons/lu'

import type { CommitInfo } from '@s4wave/sdk/git/repo.pb.js'
import { ViewerNotice } from '@s4wave/web/object/ViewerNotice.js'
import { Button } from '@s4wave/web/ui/button.js'

import { CommitByline } from '../commits/CommitByline.js'
import { gitErrorText, gitShortHash } from '../git-copy.js'

// SelectedRefBarProps are props for the SelectedRefBar component.
export interface SelectedRefBarProps {
  lastCommit: CommitInfo | undefined
  loading: boolean
  error: Error | null
  onRetry?: () => void
  onClickCommit?: () => void
  onClickTree?: () => void
  onClickLog?: () => void
}

// SelectedRefBar displays the latest commit on the selected branch or tag.
// In a narrow pane the author and time wrap under the subject, and the
// presses stay at the row's end.
export function SelectedRefBar({
  lastCommit,
  loading,
  error,
  onRetry,
  onClickCommit,
  onClickTree,
  onClickLog,
}: SelectedRefBarProps) {
  if (loading) {
    return (
      <div
        role="status"
        className="border-foreground/8 text-foreground-alt flex items-center border-b px-3 py-1 text-xs"
      >
        Loading the latest commit…
      </div>
    )
  }

  if (error) {
    return (
      <ViewerNotice
        testId="git-latest-commit-error"
        role="alert"
        tone="alert"
        actions={
          onRetry ? (
            <Button variant="outline" size="xs" onClick={onRetry}>
              Retry
            </Button>
          ) : undefined
        }
      >
        {gitErrorText('latest', error)}
      </ViewerNotice>
    )
  }

  if (!lastCommit) return null

  const subject = lastCommit.message?.split('\n')[0] ?? ''
  const shortHash = gitShortHash(lastCommit.hash)

  return (
    <div className="border-foreground/8 flex min-w-0 items-center gap-2 border-b px-1.5 py-1 text-xs select-none">
      <button
        type="button"
        title={subject || undefined}
        className="flex min-w-0 flex-1 flex-wrap items-center gap-x-2 gap-y-0.5 rounded px-1.5 text-left hover:bg-white/[0.03]"
        onClick={onClickCommit}
      >
        <span className="text-brand shrink-0 font-mono">{shortHash}</span>
        <span className="text-foreground min-w-0 flex-1 basis-32 truncate font-medium">
          {subject}
        </span>
        <CommitByline
          author={lastCommit.authorName ?? ''}
          timestamp={lastCommit.authorTimestamp}
          prefix="by"
        />
      </button>
      {onClickTree && (
        <button
          type="button"
          aria-label="Browse files"
          className="text-foreground-alt hover:text-foreground flex shrink-0 items-center justify-center rounded p-0.5 hover:bg-white/[0.05] pointer-coarse:size-11"
          onClick={onClickTree}
          title="Browse files"
        >
          <LuFolder aria-hidden className="size-3" />
        </button>
      )}
      {onClickLog && (
        <button
          type="button"
          aria-label="Show history"
          className="text-foreground-alt hover:text-foreground flex shrink-0 items-center justify-center rounded p-0.5 hover:bg-white/[0.05] pointer-coarse:size-11"
          onClick={onClickLog}
          title="Show history"
        >
          <LuHistory aria-hidden className="size-3" />
        </button>
      )}
    </div>
  )
}
