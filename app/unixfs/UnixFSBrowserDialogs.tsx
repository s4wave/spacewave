import type { ChangeEvent, ComponentProps, RefObject } from 'react'

import type { FSHandle } from '@s4wave/sdk/unixfs/handle.js'
import type { FileEntry } from '@s4wave/web/editors/file-browser/types.js'

import {
  UnixFSContextMenu,
  type ContextMenuState,
} from './UnixFSContextMenu.js'
import { MakeSplatDialog } from '../scene/MakeSplatDialog.js'
import { UnixFSDeleteDialog } from './UnixFSDeleteDialog.js'
import { UnixFSMoveDialog } from './UnixFSMoveDialog.js'
import type { UnixFSMoveItem } from './move.js'

type UnixFSContextMenuProps = ComponentProps<typeof UnixFSContextMenu>

interface UnixFSBrowserDialogsProps {
  contextMenuProps: UnixFSContextMenuProps
  fileInputRef: RefObject<HTMLInputElement | null>
  onFileInputChange: (event: ChangeEvent<HTMLInputElement>) => void
  deleteTargets: FileEntry[] | null
  onCancelDelete: () => void
  onConfirmDelete: () => Promise<void>
  moveRootHandle: FSHandle | null | undefined
  moveDialogItems: UnixFSMoveItem[] | null
  onCancelMove: () => void
  onConfirmMove: (destinationPath: string) => Promise<void>
  // makeSplat is the video or splat file the Make a splat dialog is open on.
  makeSplat: { driveKey: string; path: string } | null
  onCloseMakeSplat: () => void
}

export function UnixFSBrowserDialogs({
  contextMenuProps,
  fileInputRef,
  onFileInputChange,
  deleteTargets,
  onCancelDelete,
  onConfirmDelete,
  moveRootHandle,
  moveDialogItems,
  onCancelMove,
  onConfirmMove,
  makeSplat,
  onCloseMakeSplat,
}: UnixFSBrowserDialogsProps) {
  return (
    <>
      <UnixFSContextMenu {...contextMenuProps} />
      <input
        ref={fileInputRef}
        type="file"
        multiple
        data-testid="unixfs-upload-input"
        className="hidden"
        onChange={onFileInputChange}
      />
      {deleteTargets?.length ? (
        <UnixFSDeleteDialog
          targets={deleteTargets}
          onCancel={onCancelDelete}
          onConfirm={onConfirmDelete}
        />
      ) : null}
      {moveDialogItems && moveRootHandle ? (
        <UnixFSMoveDialog
          rootHandle={moveRootHandle}
          moveItems={moveDialogItems}
          onOpenChange={(open) => {
            if (!open) onCancelMove()
          }}
          onConfirm={onConfirmMove}
        />
      ) : null}
      {makeSplat ? (
        <MakeSplatDialog {...makeSplat} onClose={onCloseMakeSplat} />
      ) : null}
    </>
  )
}

export type { ContextMenuState }
