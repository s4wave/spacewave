import { useCallback, useReducer } from 'react'

import { TargetMeta } from '@s4wave/sdk/prom/prom.pb.js'
import { cn } from '@s4wave/web/style/utils.js'
import { Button } from '@s4wave/web/ui/button.js'
import { Input } from '@s4wave/web/ui/input.js'

import {
  draftFromMeta,
  initialSettings,
  parseDraft,
  reduceSettings,
  type SettingsDraft,
} from './target-settings.js'

export interface PromTargetSettingsFormProps {
  // meta is the target's settings as the World holds them now.
  meta: TargetMeta | undefined
  // online is unset while this Device is offline, which disables the form.
  online: boolean
  // onSave stores the new settings and resolves once the write lands.
  onSave: (meta: TargetMeta) => Promise<void>
  onClose: () => void
}

// PromTargetSettingsForm edits a Scrape target's URL, interval, labels and
// retention. Until the writer types, the fields follow the World, so another
// member's change shows at once. Save replaces the target's meta, which the
// scrape process reads at its next scrape.
export function PromTargetSettingsForm({
  meta,
  online,
  onSave,
  onClose,
}: PromTargetSettingsFormProps) {
  const [s, dispatch] = useReducer(reduceSettings, initialSettings)
  const draft = s.edits?.draft ?? draftFromMeta(meta)
  const parsed = parseDraft(draft, meta)
  const busy = s.save.state === 'saving'
  const changedRemotely =
    s.edits !== null && !TargetMeta.equals(s.edits.base, meta)

  // Store the parsed settings, closing the form once they land.
  const save = useCallback(async () => {
    if (!parsed.ok) return
    dispatch({ kind: 'saving' })
    try {
      await onSave(parsed.meta)
      dispatch({ kind: 'saved' })
      onClose()
    } catch (err) {
      dispatch({
        kind: 'failed',
        reason: err instanceof Error ? err.message : String(err),
      })
    }
  }, [parsed, onSave, onClose])

  const edit = (patch: Partial<SettingsDraft>) =>
    dispatch({ kind: 'edit', patch, remote: meta })
  const disabled = busy || !online
  const label = 'text-foreground-alt flex flex-col gap-1 text-xs'
  return (
    <form
      aria-label="Scrape target settings"
      className="border-foreground/8 grid w-full max-w-md gap-2 rounded-md border p-3"
      onSubmit={(e) => {
        e.preventDefault()
        if (parsed.ok && s.edits && !disabled) void save()
      }}
    >
      <label className={label}>
        URL
        <Input
          variant="wizardMono"
          placeholder="http://127.0.0.1:9100/metrics"
          value={draft.url}
          disabled={disabled}
          onChange={(e) => edit({ url: e.target.value })}
        />
      </label>
      <div className="flex gap-2">
        <label className={cn(label, 'flex-1')}>
          Every (seconds)
          <Input
            variant="wizard"
            inputMode="numeric"
            value={draft.intervalSec}
            disabled={disabled}
            onChange={(e) => edit({ intervalSec: e.target.value })}
          />
        </label>
        <label className={cn(label, 'flex-1')}>
          Keeps (days)
          <Input
            variant="wizard"
            inputMode="numeric"
            value={draft.retentionDays}
            disabled={disabled}
            onChange={(e) => edit({ retentionDays: e.target.value })}
          />
        </label>
      </div>
      <label className={label}>
        Labels, one name=value per line
        <textarea
          rows={3}
          spellCheck={false}
          value={draft.labels}
          disabled={disabled}
          className="border-foreground/10 bg-background-primary text-foreground rounded border px-2 py-1 font-mono text-xs"
          onChange={(e) => edit({ labels: e.target.value })}
        />
      </label>

      {s.edits && !parsed.ok ? (
        <p className="text-foreground-alt text-xs">{parsed.reason}</p>
      ) : null}
      {changedRemotely ? (
        <p className="text-foreground-alt text-xs">
          Another member changed these settings.{' '}
          <button
            type="button"
            className="text-brand underline disabled:opacity-50"
            disabled={busy}
            onClick={() => dispatch({ kind: 'reset' })}
          >
            Show their settings
          </button>
        </p>
      ) : null}
      {s.save.state === 'failed' ? (
        <p className="text-destructive text-xs">
          Could not save: {s.save.reason}.
        </p>
      ) : null}
      {!online ? (
        <p className="text-foreground-alt text-xs">
          Saving returns once this Device is online.
        </p>
      ) : null}
      <div className="flex gap-2">
        <Button
          type="submit"
          size="sm"
          disabled={disabled || !s.edits || !parsed.ok}
        >
          {s.save.state === 'failed' ? 'Retry' : 'Save'}
        </Button>
        <Button
          type="button"
          variant="outline"
          size="sm"
          disabled={busy}
          onClick={onClose}
        >
          Cancel
        </Button>
      </div>
    </form>
  )
}
