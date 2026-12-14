import { cn } from '@s4wave/web/style/utils.js'

import {
  KV_DISPLAY_MODES,
  KV_DISPLAY_MODE_LABELS,
  type KvDisplayMode,
} from './kv-encoding.js'

interface KvDisplayModeToggleProps {
  // label names what the toggle shows, such as Show value as.
  label: string
  mode: KvDisplayMode
  onModeChange: (mode: KvDisplayMode) => void
  // unavailable maps each mode that cannot show the value to the reason,
  // shown on hover; those modes cannot be chosen.
  unavailable?: Partial<Record<KvDisplayMode, string>>
}

// KvDisplayModeToggle renders the text/hex/JSON display mode toggle. It never
// shrinks, so in a narrow pane it wraps under its field label instead.
export function KvDisplayModeToggle({
  label,
  mode,
  onModeChange,
  unavailable,
}: KvDisplayModeToggleProps) {
  return (
    <div
      role="radiogroup"
      aria-label={label}
      className="border-foreground/10 inline-flex shrink-0 overflow-hidden rounded-md border"
    >
      {KV_DISPLAY_MODES.map((option) => {
        const reason = unavailable?.[option]
        return (
          <button
            key={option}
            type="button"
            role="radio"
            aria-checked={option === mode}
            disabled={reason != null}
            title={reason}
            onClick={() => onModeChange(option)}
            className={cn(
              'micro-text px-2 py-0.5 font-medium transition-colors',
              option === mode
                ? 'bg-brand/15 text-foreground'
                : 'text-foreground-alt/60 hover:text-foreground hover:bg-foreground/5',
              'disabled:text-foreground-alt/30 disabled:cursor-not-allowed disabled:hover:bg-transparent',
            )}
          >
            {KV_DISPLAY_MODE_LABELS[option]}
          </button>
        )
      })}
    </div>
  )
}
