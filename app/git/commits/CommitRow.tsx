import { useCallback } from 'react'
import { LuChevronDown, LuChevronRight } from 'react-icons/lu'

import type { CommitInfo, DiffFileStat } from '@s4wave/sdk/git/repo.pb.js'

import { gitShortHash } from '../git-copy.js'
import { CommitByline } from './CommitByline.js'
import { DiffStatSection } from './DiffStatSection.js'

// CommitRowProps are props for the CommitRow component.
export interface CommitRowProps {
  commit: CommitInfo
  expanded: boolean
  onToggle: (hash: string) => void
  onCommitClick?: (hash: string) => void
  diffStat: DiffFileStat[] | undefined
  diffStatLoading: boolean
  onLoadDiffStat: (hash: string) => void
}

// CommitRow displays a single commit with expand/collapse for details. In a
// narrow pane the author and time wrap under the subject.
export function CommitRow({
  commit,
  expanded,
  onToggle,
  onCommitClick,
  diffStat,
  diffStatLoading,
  onLoadDiffStat,
}: CommitRowProps) {
  const hash = commit.hash ?? ''
  const shortHash = gitShortHash(hash)
  const message = commit.message ?? ''
  const subject = message.split('\n')[0]

  const handleCommitExpand = useCallback(() => {
    onToggle(hash)
    if (!expanded) {
      onLoadDiffStat(hash)
    }
  }, [hash, expanded, onToggle, onLoadDiffStat])

  const handleHashClick = useCallback(() => {
    onCommitClick?.(hash)
  }, [hash, onCommitClick])

  return (
    <div className="border-foreground/8 border-b last:border-b-0">
      <div className="flex w-full items-center gap-2 px-3 py-1 text-xs select-none hover:bg-white/[0.03]">
        <button
          type="button"
          aria-label={expanded ? 'Collapse commit' : 'Expand commit'}
          aria-expanded={expanded}
          className="shrink-0 bg-transparent p-0"
          onClick={handleCommitExpand}
        >
          {expanded ? (
            <LuChevronDown className="text-foreground-alt size-3" />
          ) : (
            <LuChevronRight className="text-foreground-alt size-3" />
          )}
        </button>
        <button
          type="button"
          aria-label={`Open commit ${shortHash}`}
          className="text-brand shrink-0 cursor-pointer bg-transparent p-0 font-mono hover:underline"
          onClick={handleHashClick}
        >
          {shortHash}
        </button>
        <button
          type="button"
          aria-expanded={expanded}
          className="flex min-w-0 flex-1 flex-wrap items-center gap-x-2 gap-y-0.5 bg-transparent p-0 text-left"
          onClick={handleCommitExpand}
        >
          <span className="text-foreground min-w-0 flex-1 basis-32 truncate">
            {subject}
          </span>
          <CommitByline
            author={commit.authorName ?? ''}
            timestamp={commit.authorTimestamp}
          />
        </button>
      </div>
      {expanded && (
        <CommitRowDetail
          commit={commit}
          diffStat={diffStat}
          diffStatLoading={diffStatLoading}
        />
      )}
    </div>
  )
}

// CommitRowDetailProps are props for the CommitRowDetail component.
interface CommitRowDetailProps {
  commit: CommitInfo
  diffStat: DiffFileStat[] | undefined
  diffStatLoading: boolean
}

// CommitRowDetail is an expanded commit row: the message body, the short
// parent hashes and the changed files.
function CommitRowDetail({
  commit,
  diffStat,
  diffStatLoading,
}: CommitRowDetailProps) {
  const body = (commit.message ?? '').split('\n').slice(1).join('\n').trim()
  const parents = commit.parentHashes ?? []
  return (
    <div className="min-w-0 bg-black/[0.02] px-3 py-2">
      {body && (
        <pre className="text-foreground mb-2 font-mono text-xs break-words whitespace-pre-wrap">
          {body}
        </pre>
      )}
      {parents.length > 0 && (
        <div className="text-foreground-alt mb-2 text-xs">
          {parents.length > 1 ? 'Parents: ' : 'Parent: '}
          {parents.map(gitShortHash).join(', ')}
        </div>
      )}
      <DiffStatSection files={diffStat} loading={diffStatLoading} />
    </div>
  )
}
