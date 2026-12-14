import type { DiffFileStat } from '@s4wave/sdk/git/repo.pb.js'
import { LoadingInline } from '@s4wave/web/ui/loading/LoadingInline.js'

// DiffStatSectionProps are props for the DiffStatSection component.
export interface DiffStatSectionProps {
  files: DiffFileStat[] | undefined
  loading: boolean
}

// DiffStatSection displays the file-level diff stats for a commit.
export function DiffStatSection({ files, loading }: DiffStatSectionProps) {
  if (loading) {
    return <LoadingInline label="Loading changed files" tone="subtle" />
  }

  if (!files || files.length === 0) {
    return (
      <div className="text-foreground-alt/70 text-xs">
        This commit changes no files.
      </div>
    )
  }

  const totalAdditions = files.reduce((sum, f) => sum + (f.additions ?? 0), 0)
  const totalDeletions = files.reduce((sum, f) => sum + (f.deletions ?? 0), 0)

  return (
    <div className="font-mono text-xs">
      {files.map((file) => (
        <div key={file.path} className="flex items-center gap-2 py-0.5">
          <span className="text-foreground min-w-0 flex-1 truncate">
            {file.path}
          </span>
          <span className="shrink-0">
            {(file.additions ?? 0) > 0 && (
              <span className="text-success">+{file.additions}</span>
            )}
            {(file.additions ?? 0) > 0 && (file.deletions ?? 0) > 0 && ' '}
            {(file.deletions ?? 0) > 0 && (
              <span className="text-destructive">-{file.deletions}</span>
            )}
          </span>
        </div>
      ))}
      <div className="border-foreground/8 text-foreground-alt mt-1 flex flex-wrap items-center gap-x-2 border-t pt-1">
        <span>
          {files.length} file{files.length !== 1 ? 's' : ''} changed
        </span>
        {totalAdditions > 0 && (
          <span className="text-success">+{totalAdditions}</span>
        )}
        {totalDeletions > 0 && (
          <span className="text-destructive">-{totalDeletions}</span>
        )}
      </div>
    </div>
  )
}
