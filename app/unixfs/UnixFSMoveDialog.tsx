import { useCallback, useMemo, useRef, useState } from 'react'
import { LuCheck, LuFolder } from 'react-icons/lu'
import type { FSHandle } from '@s4wave/sdk/unixfs/handle.js'
import { usePromise } from '@s4wave/web/hooks/usePromise.js'
import { cn } from '@s4wave/web/style/utils.js'
import { CardButton } from '@s4wave/web/ui/CardButton.js'
import {
  Command,
  CommandEmpty,
  CommandGroup,
  CommandInput,
  CommandItem,
  CommandList,
} from '@s4wave/web/ui/command.js'
import { LoadingInline } from '@s4wave/web/ui/loading/LoadingInline.js'
import { Spinner } from '@s4wave/web/ui/loading/Spinner.js'
import { FileDialog } from './FileDialog.js'
import {
  describeUnixFSMoveValidation,
  listUnixFSDirectories,
  type UnixFSDirectoryOption,
  type UnixFSMoveItem,
  validateUnixFSMove,
} from './move.js'
import { shortName } from './short-name.js'

export interface UnixFSMoveDialogProps {
  rootHandle: FSHandle
  moveItems: UnixFSMoveItem[]
  initialSelectedPath?: string | null
  onOpenChange: (open: boolean) => void
  onConfirm: (destinationPath: string) => Promise<void>
}

function getMoveDialogTitle(moveItems: UnixFSMoveItem[]): string {
  if (moveItems.length === 1) {
    return `Move ${shortName(moveItems[0].name)}`
  }
  return `Move ${moveItems.length} items`
}

// UnixFSMoveDialog renders the destination picker for same-UnixFS move actions.
export function UnixFSMoveDialog({
  rootHandle,
  moveItems,
  initialSelectedPath = null,
  onOpenChange,
  onConfirm,
}: UnixFSMoveDialogProps) {
  const initialSelectedPathRef = useRef(initialSelectedPath)
  const [selectedPath, setSelectedPath] = useState<string | null>(
    initialSelectedPathRef.current,
  )
  const [submitting, setSubmitting] = useState(false)
  const [submitError, setSubmitError] = useState<string | null>(null)

  const dirs = usePromise(
    useCallback(
      (signal: AbortSignal) => listUnixFSDirectories(rootHandle, signal),
      [rootHandle],
    ),
  )

  const validation = useMemo(() => {
    if (!selectedPath) return null
    return validateUnixFSMove(moveItems, selectedPath)
  }, [moveItems, selectedPath])
  const validationMessage = useMemo(
    () =>
      validation && !validation.accepted
        ? describeUnixFSMoveValidation(validation)
        : null,
    [validation],
  )

  const handleOpenChange = useCallback(
    (open: boolean) => {
      if (!open) {
        setSubmitError(null)
        setSubmitting(false)
      }
      onOpenChange(open)
    },
    [onOpenChange],
  )

  const handleConfirm = useCallback(async () => {
    if (!selectedPath || (validation && !validation.accepted)) return
    setSubmitting(true)
    setSubmitError(null)
    try {
      await onConfirm(selectedPath)
      handleOpenChange(false)
    } catch (err) {
      setSubmitError(
        err instanceof Error ? err.message : 'Couldn’t move the items.',
      )
      setSubmitting(false)
    }
  }, [handleOpenChange, onConfirm, selectedPath, validation])

  const confirmDisabled =
    !selectedPath ||
    submitting ||
    dirs.loading ||
    !!dirs.error ||
    (validation ? !validation.accepted : false)

  const errorMessage = validationMessage ?? submitError

  return (
    <FileDialog
      title={getMoveDialogTitle(moveItems)}
      description={{
        className: 'sr-only',
        children: 'Choose the folder to move to.',
      }}
      onClose={() => handleOpenChange(false)}
      status={
        <p
          role="status"
          title={errorMessage ? undefined : (selectedPath ?? undefined)}
          className={cn(
            'min-w-0 flex-1 text-xs',
            errorMessage
              ? 'text-destructive'
              : 'text-foreground-alt truncate font-mono',
          )}
        >
          {errorMessage ?? selectedPath}
        </p>
      }
      actions={
        <>
          <CardButton
            rank="quiet"
            label="Cancel"
            disabled={submitting}
            onClick={() => handleOpenChange(false)}
          />
          <CardButton
            rank="primary"
            label="Move"
            aria-busy={submitting || undefined}
            icon={submitting ? <Spinner size="sm" /> : undefined}
            disabled={confirmDisabled}
            onClick={() => void handleConfirm()}
          />
        </>
      }
    >
      <FolderPicker
        dirs={dirs}
        selectedPath={selectedPath}
        onSelect={(path) => {
          setSelectedPath(path)
          setSubmitError(null)
        }}
      />
    </FileDialog>
  )
}

// FolderPicker searches and lists the folders as an indented tree, with a
// check on the chosen one.
function FolderPicker({
  dirs,
  selectedPath,
  onSelect,
}: {
  dirs: {
    data: UnixFSDirectoryOption[] | null | undefined
    loading: boolean
    error: Error | null | undefined
  }
  selectedPath: string | null
  onSelect: (path: string) => void
}) {
  return (
    <div className="border-foreground/6 bg-background-card/30 overflow-hidden rounded-lg border">
      <Command label="Search folders" variant="folder">
        <CommandInput placeholder="Search folders…" />
        <CommandList className="max-h-72">
          {dirs.loading && (
            <div className="px-3 py-2">
              <LoadingInline label="Loading folders" tone="muted" size="sm" />
            </div>
          )}
          {dirs.error && (
            <p role="alert" className="text-destructive px-3 py-2 text-xs">
              Couldn’t read the folders: {dirs.error.message}
            </p>
          )}
          {!dirs.loading && !dirs.error && (
            <>
              <CommandEmpty variant="folder">No matching folders</CommandEmpty>
              <CommandGroup>
                {(dirs.data ?? []).map((dir) => (
                  <FolderRow
                    key={dir.path}
                    dir={dir}
                    chosen={selectedPath === dir.path}
                    onSelect={onSelect}
                  />
                ))}
              </CommandGroup>
            </>
          )}
        </CommandList>
      </Command>
    </div>
  )
}

function FolderRow({
  dir,
  chosen,
  onSelect,
}: {
  dir: UnixFSDirectoryOption
  chosen: boolean
  onSelect: (path: string) => void
}) {
  return (
    <CommandItem
      value={`${dir.path} ${dir.name}`}
      onSelect={() => onSelect(dir.path)}
      variant="compact"
      className="pointer-coarse:min-h-11"
    >
      <div
        className="docs-tree-indent flex min-w-0 flex-1 items-center gap-2"
        style={{ '--docs-tree-padding-left': `${dir.depth * 12}px` }}
      >
        <LuFolder className="text-file-folder-icon size-4 shrink-0" />
        <span
          className={cn('min-w-0 flex-1 truncate', chosen && 'font-medium')}
        >
          {dir.name}
        </span>
      </div>
      <LuCheck
        aria-hidden
        className={cn('text-brand size-3.5 shrink-0', !chosen && 'invisible')}
      />
    </CommandItem>
  )
}
