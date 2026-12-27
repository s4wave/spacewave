import { LuFile, LuFolder } from 'react-icons/lu'

import type { FileEntry } from '@s4wave/web/editors/file-browser/types.js'
import { CardButton } from '@s4wave/web/ui/CardButton.js'

import { FileDialog } from './FileDialog.js'
import { shortName } from './short-name.js'

// deleteCopy names what goes: the one entry by name, or how many, and whether
// folders take their contents with them.
function deleteCopy(targets: FileEntry[]): {
  title: string
  description: string
} {
  const folders = targets.filter((entry) => entry.isDir).length
  const title =
    targets.length === 1
      ? `Delete ${shortName(targets[0].name)}?`
      : `Delete ${targets.length} items?`
  if (!folders) return { title, description: 'You can’t undo this.' }
  const inside =
    targets.length === 1 ? 'it' : folders === 1 ? 'the folder' : 'the folders'
  return {
    title,
    description: `You’ll also delete everything in ${inside}. You can’t undo this.`,
  }
}

// deleteListLimit is how many of several entries the dialog names.
const deleteListLimit = 5

// DeleteList names the entries that go when there are several, the first few
// by name and the rest as a count.
function DeleteList({ targets }: { targets: FileEntry[] }) {
  const shown = targets.slice(0, deleteListLimit)
  const more = targets.length - shown.length
  return (
    <ul className="border-foreground/6 bg-background-card/30 divide-foreground/6 divide-y rounded-lg border text-xs">
      {shown.map((entry) => (
        <li
          key={entry.id}
          className="text-foreground flex min-w-0 items-center gap-2 px-3.5 py-2"
        >
          {entry.isDir ? (
            <LuFolder
              aria-hidden
              className="text-file-folder-icon size-4 shrink-0"
            />
          ) : (
            <LuFile
              aria-hidden
              className="text-foreground-alt/70 size-4 shrink-0"
            />
          )}
          <span className="min-w-0 truncate" title={entry.name}>
            {shortName(entry.name)}
          </span>
        </li>
      ))}
      {more > 0 && (
        <li className="text-foreground-alt/70 px-3.5 py-2">and {more} more</li>
      )}
    </ul>
  )
}

// UnixFSDeleteDialog asks before the browser deletes targets.
export function UnixFSDeleteDialog({
  targets,
  onCancel,
  onConfirm,
}: {
  targets: FileEntry[]
  onCancel: () => void
  onConfirm: () => Promise<void>
}) {
  const { title, description } = deleteCopy(targets)
  return (
    <FileDialog
      title={title}
      description={{ children: description }}
      className="sm:max-w-md"
      onClose={onCancel}
      actions={
        <>
          <CardButton rank="quiet" label="Cancel" onClick={onCancel} />
          <CardButton
            rank="destructive"
            label="Delete"
            onClick={() => void onConfirm()}
          />
        </>
      }
    >
      {targets.length > 1 && <DeleteList targets={targets} />}
    </FileDialog>
  )
}
