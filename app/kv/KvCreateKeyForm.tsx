import { useCallback, useMemo, useState } from 'react'
import { LuPlus, LuX } from 'react-icons/lu'

import {
  ViewerNotice,
  ViewerSectionHeading,
} from '@s4wave/web/object/ViewerNotice.js'
import { Button } from '@s4wave/web/ui/button.js'

import { KvValueEditor } from './KvValueEditor.js'
import { parseValue, type KvDisplayMode } from './kv-encoding.js'
import { kvWriteErrorText, type KvWriteError } from './kv-viewer.js'

interface KvCreateKeyFormProps {
  onCreate: (key: Uint8Array, value: Uint8Array) => Promise<void>
  onCancel: () => void
  mutationError: KvWriteError | null
}

// KvCreateKeyForm fills the right pane with a new key and value, using the
// shared display-mode editors, and submits them as a single write. Its heading
// stays above the scrolling fields, and a failed write shows as a notice under
// the heading.
export function KvCreateKeyForm({
  onCreate,
  onCancel,
  mutationError,
}: KvCreateKeyFormProps) {
  const [keyDraft, setKeyDraft] = useState('')
  const [keyMode, setKeyMode] = useState<KvDisplayMode>('text')
  const [valueDraft, setValueDraft] = useState('')
  const [valueMode, setValueMode] = useState<KvDisplayMode>('text')
  const [busy, setBusy] = useState(false)

  const keyError = useMemo(
    () => parseDraftError(keyDraft, keyMode),
    [keyDraft, keyMode],
  )
  const valueError = useMemo(
    () => parseDraftError(valueDraft, valueMode),
    [valueDraft, valueMode],
  )

  const keyEmpty = keyDraft.length === 0
  const canCreate = !keyEmpty && keyError == null && valueError == null && !busy

  const handleCreate = useCallback(async () => {
    let key: Uint8Array
    let value: Uint8Array
    try {
      key = parseValue(keyDraft, keyMode)
      value = parseValue(valueDraft, valueMode)
    } catch {
      return
    }
    if (key.length === 0) return
    setBusy(true)
    try {
      await onCreate(key, value)
    } finally {
      setBusy(false)
    }
  }, [keyDraft, keyMode, valueDraft, valueMode, onCreate])

  return (
    <div className="flex h-full flex-col">
      <div className="border-foreground/8 flex shrink-0 items-center gap-2 border-b pe-1">
        <div className="min-w-0 flex-1">
          <ViewerSectionHeading icon={<LuPlus />} ruled={false}>
            New key
          </ViewerSectionHeading>
        </div>
        <Button
          variant="ghost"
          size="icon"
          onClick={onCancel}
          disabled={busy}
          aria-label="Cancel new key"
          className="size-6 shrink-0"
        >
          <LuX className="size-3.5" />
        </Button>
      </div>
      {mutationError ? (
        <ViewerNotice testId="kv-write-error" role="alert" tone="alert">
          {kvWriteErrorText(mutationError)}
        </ViewerNotice>
      ) : null}
      <div className="viewer-inset min-h-0 flex-1 space-y-3 overflow-auto">
        <KvValueEditor
          label="Key"
          ariaLabel="New key"
          draft={keyDraft}
          onDraftChange={setKeyDraft}
          mode={keyMode}
          onModeChange={setKeyMode}
          parseError={keyError}
          disabled={busy}
          rows={2}
        />
        <KvValueEditor
          label="Value"
          ariaLabel="New key value"
          draft={valueDraft}
          onDraftChange={setValueDraft}
          mode={valueMode}
          onModeChange={setValueMode}
          parseError={valueError}
          disabled={busy}
          rows={6}
        />
        <div className="flex flex-wrap items-center gap-2">
          <Button
            onClick={() => void handleCreate()}
            disabled={!canCreate}
            variant="brandOutline"
            size="toolbar"
          >
            <LuPlus className="size-3.5" />
            {busy ? 'Adding…' : 'Add key'}
          </Button>
        </div>
      </div>
    </div>
  )
}

// parseDraftError is why draft cannot be read in mode, or null when it can or
// is still empty.
function parseDraftError(draft: string, mode: KvDisplayMode): string | null {
  if (draft.length === 0) return null
  try {
    parseValue(draft, mode)
    return null
  } catch (err) {
    return err instanceof Error ? err.message : String(err)
  }
}
