import { formatRelativeTime } from '../util.js'

// CommitBylineProps are props for the CommitByline component.
export interface CommitBylineProps {
  // author is the commit author's name, or empty.
  author: string
  // timestamp is the author time in Unix seconds.
  timestamp: bigint | undefined
  // prefix leads the author's name, such as "by".
  prefix?: string
}

// CommitByline is a commit's author and relative time on one line. The name
// truncates and the time stays whole, so the line fits the narrowest pane.
export function CommitByline({ author, timestamp, prefix }: CommitBylineProps) {
  const timeAgo = formatRelativeTime(timestamp)
  if (!author && !timeAgo) return null
  return (
    <span className="flex max-w-full min-w-0 items-center gap-2">
      {author && (
        <span className="text-foreground-alt min-w-0 truncate">
          {prefix ? `${prefix} ${author}` : author}
        </span>
      )}
      {timeAgo && (
        <span className="text-foreground-alt/70 shrink-0">{timeAgo}</span>
      )}
    </span>
  )
}
