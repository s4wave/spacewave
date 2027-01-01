import { useMemo } from 'react'
import { LuCombine, LuDownload, LuSave } from 'react-icons/lu'

import type { UnixFSTextFile } from '@s4wave/web/hooks/useUnixFSHandle.js'
import { cn } from '@s4wave/web/style/utils.js'
import { DashboardButton } from '@s4wave/web/ui/DashboardButton.js'

import { diffLines } from './line-merge.js'

// maxShownLines bounds the difference drawn for two very different versions.
const maxShownLines = 200

interface NoteConflictProps {
  // mine is the whole note as the editor shows it.
  mine: string
  // theirs is the stored version the editor does not show.
  theirs: UnixFSTextFile
  // error is the failure of the last choice's write, or empty.
  error: string
  onKeepBoth: () => void
  onUseTheirs: () => void
  onKeepMine: () => void
}

/**
 * NoteConflict shows how the stored note differs from the text in the editor,
 * and asks the person what to keep. Nothing is written until they choose.
 */
function NoteConflict({
  mine,
  theirs,
  error,
  onKeepBoth,
  onUseTheirs,
  onKeepMine,
}: NoteConflictProps) {
  const removed = theirs.version === null
  return (
    <section
      aria-label="Note changed elsewhere"
      className="border-warning/30 bg-warning/8 text-foreground shrink-0 border-b px-3 py-2 text-xs"
    >
      <p role="alert" className="leading-snug">
        {removed
          ? 'This note was deleted elsewhere. Your copy is still here, but it isn’t saved.'
          : 'This note changed elsewhere while you were editing. Your edits are still here, and they’ll save once you choose what to keep.'}
      </p>
      {!removed && <NoteDifference mine={mine} theirs={theirs.text} />}
      {error && (
        <p role="alert" className="text-destructive mt-1 break-words">
          Failed to save note: {error}
        </p>
      )}
      <div className="mt-2 flex flex-wrap gap-2">
        {removed ? (
          <DashboardButton
            icon={<LuSave className="size-3.5" />}
            variant="primary"
            onClick={onKeepMine}
          >
            Save it again
          </DashboardButton>
        ) : (
          <>
            <DashboardButton
              icon={<LuCombine className="size-3.5" />}
              variant="primary"
              onClick={onKeepBoth}
            >
              Keep both
            </DashboardButton>
            <DashboardButton
              icon={<LuDownload className="size-3.5" />}
              onClick={onUseTheirs}
            >
              Use theirs
            </DashboardButton>
            <DashboardButton
              icon={<LuSave className="size-3.5" />}
              onClick={onKeepMine}
            >
              Save over theirs
            </DashboardButton>
          </>
        )}
      </div>
    </section>
  )
}

interface NoteDifferenceProps {
  mine: string
  theirs: string
}

// NoteDifference lists the lines that only one of the two versions holds.
function NoteDifference({ mine, theirs }: NoteDifferenceProps) {
  const lines = useMemo(() => differentLines(mine, theirs), [mine, theirs])
  const hidden = lines.length - maxShownLines
  return (
    <div
      role="group"
      aria-label="Differences"
      tabIndex={0}
      className="border-foreground/8 bg-background-primary focus-visible:ring-brand mt-2 max-h-40 overflow-auto rounded border font-mono outline-none focus-visible:ring-2"
    >
      {lines.slice(0, maxShownLines).map((line) => (
        <div key={line.key} className="flex gap-2 px-2 py-0.5">
          <span
            className={cn(
              'w-12 shrink-0 select-none',
              line.side === 'theirs' ? 'text-warning' : 'text-foreground-alt',
            )}
          >
            {line.side === 'theirs' ? 'Theirs' : 'Yours'}
          </span>
          <span className="min-w-0 flex-1 break-words whitespace-pre-wrap">
            {line.text || ' '}
          </span>
        </div>
      ))}
      {hidden > 0 && (
        <p className="text-foreground-alt px-2 py-0.5">
          {hidden} more different lines
        </p>
      )}
    </div>
  )
}

interface DifferentLine {
  key: string
  side: 'mine' | 'theirs'
  text: string
}

// differentLines returns the lines that differ, each change's own lines before
// the other writer's.
function differentLines(mine: string, theirs: string): DifferentLine[] {
  const mineLines = mine.split('\n')
  const theirLines = theirs.split('\n')
  return diffLines(mineLines, theirLines).flatMap((change) => [
    ...mineLines.slice(change.start, change.end).map((text, i) => ({
      key: `mine:${change.start + i}`,
      side: 'mine' as const,
      text,
    })),
    ...theirLines.slice(change.nextStart, change.nextEnd).map((text, i) => ({
      key: `theirs:${change.nextStart + i}`,
      side: 'theirs' as const,
      text,
    })),
  ])
}

export default NoteConflict
