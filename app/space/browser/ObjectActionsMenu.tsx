import { useId } from 'react'
import {
  LuArrowRight,
  LuCheck,
  LuCopy,
  LuExternalLink,
  LuHouse,
  LuPencil,
  LuPlus,
  LuTrash2,
  LuX,
} from 'react-icons/lu'

import { DashboardButton } from '@s4wave/web/ui/DashboardButton.js'
import {
  DropdownMenu,
  DropdownMenuContent,
  DropdownMenuItem,
  DropdownMenuSeparator,
  DropdownMenuTrigger,
} from '@s4wave/web/ui/DropdownMenu.js'
import { DropdownMenuGhostAnchor } from '@s4wave/web/ui/DropdownMenuGhostAnchor.js'
import { Input } from '@s4wave/web/ui/input.js'
import { toast } from '@s4wave/web/ui/toast.js'
import {
  DeleteObjectDialog,
  SetIndexDialog,
} from '@s4wave/web/object/ObjectConfirmDialog.js'

// ObjectWrites are the row actions' effects on the Space. Each write returns
// once the World holds it, or throws why it failed.
export interface ObjectWrites {
  // openViewer opens the object in its own viewer.
  openViewer: (objectKey: string) => void
  setIndex: (objectKey: string) => Promise<void>
  rename: (objectKey: string, nextKey: string) => Promise<void>
  remove: (objectKey: string) => Promise<void>
  // newObject opens the Space's object wizard.
  newObject: () => void
  // canDelete is the Space's delete permission; without it Delete is absent.
  canDelete: boolean
  // indexPath is the key of the Space's index object.
  indexPath: string
}

import type { MenuEvent, MenuState } from './object-actions-menu-state.js'

export type { MenuEvent, MenuState } from './object-actions-menu-state.js'

// ObjectActionsMenu is an object row's actions at the press that opened them,
// in the tree or the search results: open in the viewer, copy the key, and
// the writes. Rename edits in the menu; Delete and Set as index close it and
// ask in the same dialogs object details uses.
export function ObjectActionsMenu({
  state,
  dispatch,
  writes,
}: {
  state: MenuState
  dispatch: (event: MenuEvent) => void
  writes: ObjectWrites
}) {
  // run saves a rename, closing the menu once it lands, or reports its
  // failure and keeps the form.
  const run = (write: () => Promise<void>) => {
    dispatch({ type: 'save' })
    write().then(
      () => dispatch({ type: 'close' }),
      (err: unknown) => {
        toast.error(err instanceof Error ? err.message : String(err))
        dispatch({ type: 'failed' })
      },
    )
  }

  const close = (open: boolean) => {
    if (!open) dispatch({ type: 'close' })
  }
  const menuOpen = state.step === 'actions' || state.step === 'rename'
  return (
    <>
      <DropdownMenu open={menuOpen} onOpenChange={close}>
        <DropdownMenuTrigger asChild>
          <DropdownMenuGhostAnchor
            x={state.step !== 'closed' ? state.x : 0}
            y={state.step !== 'closed' ? state.y : 0}
          />
        </DropdownMenuTrigger>
        <DropdownMenuContent align="start" side="bottom">
          {state.step === 'actions' ? (
            <ActionsList state={state} dispatch={dispatch} writes={writes} />
          ) : null}
          {state.step === 'rename' ? (
            <RenameForm
              objectKey={state.objectKey}
              draft={state.draft}
              saving={state.saving}
              onEdit={(draft) => dispatch({ type: 'edit', draft })}
              onCancel={() => dispatch({ type: 'close' })}
              onSave={() => {
                const next = state.draft.trim()
                if (!next || state.saving) return
                if (next === state.objectKey) {
                  dispatch({ type: 'close' })
                  return
                }
                run(() => writes.rename(state.objectKey, next))
              }}
            />
          ) : null}
        </DropdownMenuContent>
      </DropdownMenu>
      {state.step === 'delete' ? (
        <DeleteObjectDialog
          objectKey={state.objectKey}
          open
          onOpenChange={close}
          onConfirm={() => writes.remove(state.objectKey)}
        />
      ) : null}
      {state.step === 'index' ? (
        <SetIndexDialog
          objectKey={state.objectKey}
          open
          onOpenChange={close}
          onConfirm={() => writes.setIndex(state.objectKey)}
        />
      ) : null}
    </>
  )
}

// ActionsList is the menu's first step: every action on the object.
function ActionsList({
  state,
  dispatch,
  writes,
}: {
  state: { objectKey: string }
  dispatch: (event: MenuEvent) => void
  writes: ObjectWrites
}) {
  const { objectKey } = state
  // keep stops a press that opens the next step from closing the menu.
  const keep = (e: Event) => e.preventDefault()
  return (
    <>
      <DropdownMenuItem onClick={() => writes.openViewer(objectKey)}>
        <LuExternalLink className="size-3.5" />
        Open
      </DropdownMenuItem>
      <DropdownMenuItem
        onClick={() => void navigator.clipboard.writeText(objectKey)}
      >
        <LuCopy className="size-3.5" />
        Copy key
      </DropdownMenuItem>
      <DropdownMenuSeparator />
      <DropdownMenuItem
        onSelect={keep}
        onClick={() => dispatch({ type: 'ask', step: 'rename' })}
      >
        <LuPencil className="size-3.5" />
        Rename key
      </DropdownMenuItem>
      {objectKey !== writes.indexPath ? (
        <DropdownMenuItem
          onSelect={keep}
          onClick={() => dispatch({ type: 'ask', step: 'index' })}
        >
          <LuHouse className="size-3.5" />
          Set as index
        </DropdownMenuItem>
      ) : null}
      <DropdownMenuItem onClick={writes.newObject}>
        <LuPlus className="size-3.5" />
        New object
      </DropdownMenuItem>
      {writes.canDelete ? (
        <>
          <DropdownMenuSeparator />
          <DropdownMenuItem
            variant="destructive"
            onSelect={keep}
            onClick={() => dispatch({ type: 'ask', step: 'delete' })}
          >
            <LuTrash2 className="size-3.5" />
            Delete
          </DropdownMenuItem>
        </>
      ) : null}
    </>
  )
}

// RenameForm edits an object's key. Enter saves and Escape cancels.
function RenameForm({
  objectKey,
  draft,
  saving,
  onEdit,
  onCancel,
  onSave,
}: {
  objectKey: string
  draft: string
  saving: boolean
  onEdit: (draft: string) => void
  onCancel: () => void
  onSave: () => void
}) {
  const inputId = useId()
  return (
    <div className="w-80 p-2">
      <div className="border-foreground/6 bg-background-card/30 overflow-hidden rounded-lg border">
        <div className="border-foreground/8 flex h-9 items-center gap-2 border-b px-3">
          <span className="bg-brand/10 flex size-5 shrink-0 items-center justify-center rounded-md">
            <LuPencil className="text-brand size-3" />
          </span>
          <div className="text-foreground text-xs font-medium tracking-tight select-none">
            Rename key
          </div>
        </div>
        <div className="space-y-3 p-3.5">
          <div className="text-foreground-alt flex items-center gap-2 text-xs">
            <span className="border-foreground/6 bg-background/20 min-w-0 truncate rounded-md border px-2 py-1 font-mono">
              {objectKey}
            </span>
            <LuArrowRight className="size-3 shrink-0" />
            <span className="shrink-0">new key</span>
          </div>
          <div className="space-y-2">
            <label
              htmlFor={inputId}
              className="text-foreground text-xs font-medium select-none"
            >
              New object key
            </label>
            <Input
              ref={(node) => node?.focus()}
              id={inputId}
              value={draft}
              onChange={(e) => onEdit(e.currentTarget.value)}
              onKeyDown={(e) => {
                if (e.key === 'Enter') onSave()
                if (e.key === 'Escape') onCancel()
              }}
              disabled={saving}
              variant="configMono"
            />
            <p className="text-foreground-alt text-xs">
              Keys below it move with it.
            </p>
          </div>
        </div>
        <div className="border-foreground/8 flex items-center justify-end gap-2 border-t px-3 py-2.5">
          <DashboardButton
            type="button"
            icon={<LuX className="size-3.5" />}
            onClick={onCancel}
            disabled={saving}
          >
            Cancel
          </DashboardButton>
          <DashboardButton
            type="button"
            icon={<LuCheck className="size-3.5" />}
            onClick={onSave}
            disabled={!draft.trim() || saving}
            variant="primary"
          >
            {saving ? 'Saving…' : 'Rename'}
          </DashboardButton>
        </div>
      </div>
    </div>
  )
}
