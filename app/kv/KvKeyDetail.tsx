import { useCallback, useMemo, useState } from 'react'
import { LuSave, LuTrash2, LuUndo2 } from 'react-icons/lu'

import {
  useResource,
  type Resource,
} from '@aptre/bldr-sdk/hooks/useResource.js'
import { ViewerNotice } from '@s4wave/web/object/ViewerNotice.js'
import { Button } from '@s4wave/web/ui/button.js'
import { LoadingInline } from '@s4wave/web/ui/loading/LoadingInline.js'

import type { KvStore } from '@s4wave/sdk/kv/kv.js'

import { KvValueEditor } from './KvValueEditor.js'
import {
  KV_DISPLAY_MODES,
  KV_DISPLAY_MODE_LABELS,
  canRender,
  detectMode,
  parseValue,
  renderValue,
  type KvDisplayMode,
} from './kv-encoding.js'
import {
  kvWriteErrorText,
  type KvKeyRow,
  type KvWriteError,
} from './kv-viewer.js'

interface KvKeyDetailProps {
  handle: Resource<KvStore>
  row: KvKeyRow
  onSave: (value: Uint8Array) => Promise<void>
  onDelete: () => Promise<void>
  mutationError: KvWriteError | null
}

// KvKeyDetail shows the selected key's value with a display-mode toggle, an
// update flow with dirty tracking and save/discard, and a delete confirm. The
// header shows the whole key, wrapping a long one, and a failed read or write
// shows as a notice under it.
export function KvKeyDetail({
  handle,
  row,
  onSave,
  onDelete,
  mutationError,
}: KvKeyDetailProps) {
  const valueResource = useResource(
    handle,
    async (kv, signal) => {
      if (!kv) return null
      return kv.get(row.key, signal)
    },
    [row.label],
  )

  const loadedValue = valueResource.value?.data ?? null
  const readError = valueResource.error

  return (
    <div className="flex h-full flex-col">
      <div className="border-foreground/8 viewer-inset-x flex shrink-0 items-baseline gap-2 border-b py-2">
        <span
          title={row.label}
          className="text-foreground line-clamp-3 min-w-0 flex-1 font-mono text-xs break-all"
        >
          {row.label}
        </span>
        <span className="text-foreground-alt/60 shrink-0 text-xs whitespace-nowrap tabular-nums">
          {row.byteLength} B
        </span>
      </div>
      {readError ? (
        <ViewerNotice
          testId="kv-read-error"
          role="alert"
          tone="alert"
          actions={
            <Button
              variant="ghost"
              size="toolbarText"
              onClick={valueResource.retry}
            >
              Retry
            </Button>
          }
        >
          {`Couldn't load this key's value: ${readError.message}`}
        </ViewerNotice>
      ) : null}
      {mutationError ? (
        <ViewerNotice testId="kv-write-error" role="alert" tone="alert">
          {kvWriteErrorText(mutationError)}
        </ViewerNotice>
      ) : null}
      <div className="viewer-inset min-h-0 flex-1 overflow-auto">
        {valueResource.loading && !loadedValue ? (
          <LoadingInline label="Loading value" tone="muted" />
        ) : null}
        {loadedValue ? (
          <KvKeyEditorPane
            key={row.label}
            loadedValue={loadedValue}
            onSave={onSave}
            onDelete={onDelete}
          />
        ) : null}
      </div>
    </div>
  )
}

interface KvKeyEditorPaneProps {
  loadedValue: Uint8Array
  onSave: (value: Uint8Array) => Promise<void>
  onDelete: () => Promise<void>
}

// KvKeyEditorPane edits one loaded value. Its presses wrap to a second row in
// a narrow pane, with Delete and its confirm kept together at the right.
function KvKeyEditorPane({
  loadedValue,
  onSave,
  onDelete,
}: KvKeyEditorPaneProps) {
  const [mode, setMode] = useState<KvDisplayMode>(() => detectMode(loadedValue))
  const savedDraft = useMemo(
    () => renderValue(loadedValue, mode),
    [loadedValue, mode],
  )
  const [prevSavedDraft, setPrevSavedDraft] = useState(savedDraft)
  const [draft, setDraft] = useState(savedDraft)
  const [busy, setBusy] = useState<'save' | 'delete' | null>(null)
  const [confirmingDelete, setConfirmingDelete] = useState(false)

  // Re-render the saved value when the display mode or saved value changes.
  if (prevSavedDraft !== savedDraft) {
    setPrevSavedDraft(savedDraft)
    setDraft(savedDraft)
  }

  // unavailableModes are the modes the saved value cannot show in, so the
  // toggle never asks renderValue for a view it would throw on.
  const unavailableModes = useMemo(() => {
    const out: Partial<Record<KvDisplayMode, string>> = {}
    for (const option of KV_DISPLAY_MODES) {
      if (!canRender(loadedValue, option)) {
        out[option] = `This value isn't valid ${KV_DISPLAY_MODE_LABELS[option]}`
      }
    }
    return out
  }, [loadedValue])

  const dirty = draft !== savedDraft

  const parseError = useMemo(() => {
    if (!dirty) return null
    try {
      parseValue(draft, mode)
      return null
    } catch (err) {
      return err instanceof Error ? err.message : String(err)
    }
  }, [draft, mode, dirty])

  const handleSave = useCallback(async () => {
    let value: Uint8Array
    try {
      value = parseValue(draft, mode)
    } catch {
      return
    }
    setBusy('save')
    try {
      await onSave(value)
    } finally {
      setBusy(null)
    }
  }, [draft, mode, onSave])

  const handleDiscard = useCallback(() => {
    setDraft(savedDraft)
  }, [savedDraft])

  const handleConfirmDelete = useCallback(async () => {
    setBusy('delete')
    try {
      await onDelete()
    } finally {
      setBusy(null)
      setConfirmingDelete(false)
    }
  }, [onDelete])

  return (
    <div className="space-y-3">
      <KvValueEditor
        label="Value"
        ariaLabel="Key value"
        draft={draft}
        onDraftChange={setDraft}
        mode={mode}
        onModeChange={setMode}
        unavailableModes={unavailableModes}
        parseError={parseError}
        disabled={busy !== null}
        rows={10}
      />
      <div className="flex flex-wrap items-center gap-2">
        <Button
          variant="outline"
          onClick={() => void handleSave()}
          disabled={!dirty || busy !== null || parseError != null}
          size="toolbar"
        >
          <LuSave className="size-3.5" />
          {busy === 'save' ? 'Saving…' : 'Save'}
        </Button>
        <Button
          variant="ghost"
          onClick={handleDiscard}
          disabled={!dirty || busy !== null}
          size="toolbar"
        >
          <LuUndo2 className="size-3.5" />
          Discard
        </Button>
        {confirmingDelete ? (
          <div className="ml-auto flex flex-wrap items-center justify-end gap-2">
            <span className="text-destructive/80 text-xs">
              Delete this key?
            </span>
            <Button
              variant="destructive"
              onClick={() => void handleConfirmDelete()}
              disabled={busy !== null}
              size="toolbar"
            >
              <LuTrash2 className="size-3.5" />
              {busy === 'delete' ? 'Deleting…' : 'Delete key'}
            </Button>
            <Button
              variant="ghost"
              onClick={() => setConfirmingDelete(false)}
              disabled={busy !== null}
              size="toolbarText"
            >
              Cancel
            </Button>
          </div>
        ) : (
          <Button
            onClick={() => setConfirmingDelete(true)}
            disabled={busy !== null}
            variant="dangerGhost"
            size="toolbar"
            className="ml-auto"
          >
            <LuTrash2 className="size-3.5" />
            Delete
          </Button>
        )}
      </div>
    </div>
  )
}
