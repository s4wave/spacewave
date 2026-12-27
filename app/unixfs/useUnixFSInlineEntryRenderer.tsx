import { useMemo } from 'react'
import { LuCheck, LuX } from 'react-icons/lu'

import { cn } from '@s4wave/web/style/utils.js'
import type { RenderEntryCallback } from '@s4wave/web/editors/file-browser/FileListEntry.js'
import type { FileEntry } from '@s4wave/web/editors/file-browser/types.js'

// inlineButtonClass sizes the presses beside the rename field. The outline sits
// inside, since the row clips what leaves it, and a coarse pointer gets the
// row's full 44px.
const inlineButtonClass =
  'focus-ring focus-visible:-outline-offset-2 flex size-5 shrink-0 items-center justify-center rounded transition-colors pointer-coarse:size-11'

interface UnixFSInlineEntryRendererOptions {
  newFolderName: string | null
  newFileName: string | null
  renamingEntry: FileEntry | null
  renameRef: { current: string }
  onConfirmRename: () => Promise<void>
  onCancelRename: () => void
  onNewFolderNameChange: (name: string) => void
  onNewFileNameChange: (name: string) => void
  onNewFolderConfirm: (name: string) => Promise<void>
  onNewFolderCancel: () => void
  onNewFileConfirm: (name: string) => Promise<void>
  onNewFileCancel: () => void
}

/**
 * useUnixFSInlineEntryRenderer renders the rename, new folder and new file
 * fields in their rows. Clicks inside a field stay there: the row selects on a
 * click and opens on a double click, which selects a word in a field.
 */
export function useUnixFSInlineEntryRenderer({
  newFolderName,
  newFileName,
  renamingEntry,
  renameRef,
  onConfirmRename,
  onCancelRename,
  onNewFolderNameChange,
  onNewFileNameChange,
  onNewFolderConfirm,
  onNewFolderCancel,
  onNewFileConfirm,
  onNewFileCancel,
}: UnixFSInlineEntryRendererOptions): RenderEntryCallback | undefined {
  return useMemo(() => {
    if (newFolderName === null && newFileName === null && !renamingEntry) {
      return undefined
    }
    return ({ entry, defaultNode }) => {
      const isNewFolder =
        entry.id === '__new-folder__' && newFolderName !== null
      const isNewFile = entry.id === '__new-file__' && newFileName !== null
      const isRenaming = !!renamingEntry && entry.id === renamingEntry.id
      const isNewItem = isNewFolder || isNewFile

      if (!isNewItem && !isRenaming) return defaultNode

      if (isRenaming) {
        return (
          <div
            className="flex min-w-0 flex-1 items-center gap-0.5 overflow-hidden"
            data-rename-actions="true"
            onClick={(event) => event.stopPropagation()}
            onMouseDown={(event) => event.stopPropagation()}
            onDoubleClick={(event) => event.stopPropagation()}
          >
            <input
              aria-label="Rename entry"
              ref={(element) => {
                if (!element) return
                element.focus()
                const name = renameRef.current
                const lastDot = name.lastIndexOf('.')
                element.setSelectionRange(
                  0,
                  lastDot > 0 ? lastDot : name.length,
                )
              }}
              className="bg-background text-foreground border-brand/50 min-w-0 flex-1 rounded border px-1.5 py-0.5 text-xs outline-none pointer-coarse:h-9"
              defaultValue={renameRef.current}
              onChange={(event) => {
                renameRef.current = event.target.value
              }}
              onKeyDown={(event) => {
                event.stopPropagation()
                if (event.nativeEvent.isComposing) return
                if (event.key === 'Enter') {
                  event.preventDefault()
                  void onConfirmRename()
                }
                if (event.key === 'Escape') {
                  event.preventDefault()
                  onCancelRename()
                }
              }}
              onBlur={(event) => {
                const related = event.relatedTarget as HTMLElement | null
                if (related?.closest('[data-rename-actions]')) return
                onCancelRename()
              }}
            />
            <button
              type="button"
              tabIndex={0}
              aria-label="Confirm rename"
              className={cn(
                inlineButtonClass,
                'text-brand hover:text-brand-highlight',
              )}
              onClick={(event) => {
                event.preventDefault()
                event.stopPropagation()
                void onConfirmRename()
              }}
            >
              <LuCheck aria-hidden className="size-3.5" />
            </button>
            <button
              type="button"
              tabIndex={0}
              aria-label="Cancel rename"
              className={cn(
                inlineButtonClass,
                'text-foreground-alt hover:text-foreground',
              )}
              onClick={(event) => {
                event.preventDefault()
                event.stopPropagation()
                onCancelRename()
              }}
            >
              <LuX aria-hidden className="size-3.5" />
            </button>
          </div>
        )
      }

      const value = isNewFolder ? newFolderName : newFileName!
      const placeholder = isNewFolder ? 'Folder name' : 'File name'
      const handleConfirm = isNewFolder ? onNewFolderConfirm : onNewFileConfirm
      const handleCancel = isNewFolder ? onNewFolderCancel : onNewFileCancel
      const handleNameChange = isNewFolder
        ? onNewFolderNameChange
        : onNewFileNameChange

      return (
        <div
          className="flex min-w-0 flex-1 items-center gap-2 overflow-hidden"
          onClick={(event) => event.stopPropagation()}
          onMouseDown={(event) => event.stopPropagation()}
          onDoubleClick={(event) => event.stopPropagation()}
        >
          <input
            aria-label={placeholder}
            ref={(element) => element?.focus()}
            className="bg-background text-foreground border-brand/50 min-w-0 flex-1 rounded border px-1 py-0 text-xs outline-none pointer-coarse:h-9"
            value={value}
            onChange={(event) => handleNameChange(event.target.value)}
            onKeyDown={(event) => {
              event.stopPropagation()
              if (event.nativeEvent.isComposing) return
              if (event.key === 'Enter') {
                event.preventDefault()
                void handleConfirm(event.currentTarget.value)
              }
              if (event.key === 'Escape') {
                event.preventDefault()
                handleCancel()
              }
            }}
            onBlur={(event) => {
              if (event.currentTarget.value.trim()) {
                void handleConfirm(event.currentTarget.value)
              } else {
                handleCancel()
              }
            }}
            placeholder={placeholder}
          />
        </div>
      )
    }
  }, [
    newFolderName,
    newFileName,
    renamingEntry,
    renameRef,
    onConfirmRename,
    onCancelRename,
    onNewFolderNameChange,
    onNewFileNameChange,
    onNewFolderConfirm,
    onNewFolderCancel,
    onNewFileConfirm,
    onNewFileCancel,
  ])
}
