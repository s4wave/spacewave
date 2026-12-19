import { useCallback, useRef, type KeyboardEvent, type ReactNode } from 'react'

import { cn } from '@s4wave/web/style/utils.js'

// SegmentedOption is one choice of a SegmentedControl.
export interface SegmentedOption<V extends string | number> {
  value: V
  label: ReactNode
}

// SegmentedControlProps configures a SegmentedControl.
export interface SegmentedControlProps<V extends string | number> {
  // label names the choice for assistive technology.
  label: string
  options: readonly SegmentedOption<V>[]
  value: V | null
  onChange: (value: V) => void
  disabled?: boolean
  className?: string
}

// stepKeys maps each arrow key to the direction it moves the selection.
const stepKeys: Record<string, number> = {
  ArrowLeft: -1,
  ArrowUp: -1,
  ArrowRight: 1,
  ArrowDown: 1,
}

/**
 * SegmentedControl picks one of a few values in a row of equal segments. It
 * is a radio group: Tab reaches the selected segment, and the arrow keys
 * move the selection, wrapping at the ends, as native radios do.
 */
export function SegmentedControl<V extends string | number>({
  label,
  options,
  value,
  onChange,
  disabled = false,
  className,
}: SegmentedControlProps<V>) {
  const groupRef = useRef<HTMLDivElement>(null)
  const handleKeyDown = useCallback(
    (event: KeyboardEvent<HTMLDivElement>) => {
      // Arrow keys move the choice and the focus together, wrapping at the ends.
      if (disabled) return
      const step = stepKeys[event.key]
      if (!step || options.length === 0) return
      event.preventDefault()
      const index = options.findIndex((option) => option.value === value)
      const start = index < 0 ? 0 : index
      const next = (start + step + options.length) % options.length
      onChange(options[next].value)
      groupRef.current
        ?.querySelectorAll<HTMLButtonElement>('[role=radio]')
        [next]?.focus()
    },
    [disabled, onChange, options, value],
  )

  return (
    <div
      ref={groupRef}
      role="radiogroup"
      aria-label={label}
      onKeyDown={handleKeyDown}
      className={cn(
        'bg-foreground/5 grid auto-cols-fr grid-flow-col gap-0.5 rounded-md p-0.5',
        className,
      )}
    >
      {options.map((option, idx) => {
        const selected = option.value === value
        const focusable = selected || (value === null && idx === 0)
        return (
          <button
            key={option.value}
            type="button"
            role="radio"
            aria-checked={selected}
            disabled={disabled}
            tabIndex={focusable ? 0 : -1}
            onClick={() => onChange(option.value)}
            className={cn(
              'focus-visible:ring-ring/50 h-7 min-w-0 truncate rounded px-1 text-xs font-medium tabular-nums transition-colors outline-none focus-visible:ring-2 disabled:cursor-default',
              selected
                ? 'bg-background text-foreground shadow-sm'
                : 'text-foreground-alt hover:text-foreground disabled:hover:text-foreground-alt',
              disabled && !selected && 'opacity-45',
            )}
          >
            {option.label}
          </button>
        )
      })}
    </div>
  )
}
