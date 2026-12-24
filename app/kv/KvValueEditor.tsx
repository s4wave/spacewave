import { useCallback, useId } from 'react'

import { cn } from '@s4wave/web/style/utils.js'

import { KvDisplayModeToggle } from './KvDisplayModeToggle.js'
import type { KvDisplayMode } from './kv-encoding.js'

interface KvValueEditorProps {
  label: string
  draft: string
  onDraftChange: (draft: string) => void
  mode: KvDisplayMode
  onModeChange: (mode: KvDisplayMode) => void
  // unavailableModes maps each display mode that cannot show the draft to
  // the reason.
  unavailableModes?: Partial<Record<KvDisplayMode, string>>
  parseError: string | null
  disabled?: boolean
  rows?: number
  ariaLabel: string
}

// KvValueEditor renders a labeled value textarea with a display-mode toggle and
// inline parse error, shared by the create and update flows. The label row
// wraps the toggle under the label when a narrow pane cannot fit both.
export function KvValueEditor({
  label,
  draft,
  onDraftChange,
  mode,
  onModeChange,
  unavailableModes,
  parseError,
  disabled,
  rows = 6,
  ariaLabel,
}: KvValueEditorProps) {
  const textareaId = useId()
  const errorId = useId()
  const updateDraft = useCallback(
    (event: React.ChangeEvent<HTMLTextAreaElement>) => {
      onDraftChange(event.target.value)
    },
    [onDraftChange],
  )

  return (
    <div className="min-w-0 space-y-1.5">
      <div className="flex flex-wrap items-center justify-between gap-x-2 gap-y-1">
        <label
          htmlFor={textareaId}
          className="text-foreground text-xs font-medium select-none"
        >
          {label}
        </label>
        <KvDisplayModeToggle
          label={`Show ${label.toLowerCase()} as`}
          mode={mode}
          onModeChange={onModeChange}
          unavailable={unavailableModes}
        />
      </div>
      <textarea
        id={textareaId}
        value={draft}
        onChange={updateDraft}
        disabled={disabled}
        rows={rows}
        aria-label={ariaLabel}
        aria-invalid={parseError ? true : undefined}
        aria-describedby={parseError ? errorId : undefined}
        spellCheck={false}
        className={cn(
          'border-foreground/10 bg-background/20 text-foreground block w-full min-w-0 rounded-md border px-2.5 py-1.5 font-mono text-xs',
          'placeholder:text-foreground-alt/60 focus-visible:border-brand/50 focus-visible:ring-brand/15 focus-visible:ring-3 focus-visible:outline-none',
          'disabled:cursor-not-allowed disabled:opacity-50',
          parseError && 'border-destructive/60',
        )}
      />
      {parseError ? (
        <p id={errorId} className="text-destructive text-xs break-words">
          {parseError}
        </p>
      ) : null}
    </div>
  )
}
