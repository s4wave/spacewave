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
    />
  )
}
