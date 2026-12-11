import { cn } from '@s4wave/web/style/utils.js'

import { formatKeyCombo, type KeybindingPlatform } from './key-combo.js'

export interface ShortcutProps {
  // steps is the shortcut as stored: one combo, or the steps of a sequence.
  steps: readonly string[]
  platform?: KeybindingPlatform
  // muted draws a shortcut that does not run, such as one another command
  // took.
  muted?: boolean
  className?: string
}

// Shortcut draws a shortcut as keycaps, one per step, in the platform's own
// notation. It is the one way a shortcut is drawn on a screen.
export function Shortcut({ steps, platform, muted, className }: ShortcutProps) {
  return (
    <span className={cn('inline-flex items-center gap-1', className)}>
      {steps.map((step, index) => (
        <kbd
          // A sequence can repeat a step, so the key is the path to it.
          key={steps.slice(0, index + 1).join(' ')}
          className={cn(
            'border-foreground/10 bg-foreground/5 min-w-6 rounded border px-1.5 py-0.5 text-center font-display text-xs leading-4 font-medium whitespace-nowrap',
            muted ? 'text-foreground-alt/60 line-through' : 'text-foreground',
          )}
        >
          {formatKeyCombo(step, platform)}
        </kbd>
      ))}
    </span>
  )
}
