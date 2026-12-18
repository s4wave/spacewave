// Adapted from the filter chips of Beautiful UI's FilterTable
// (https://www.beautifului.dev/#filter-table).
// Copyright (c) 2026 Shane Levine. Licensed under the MIT License; the full
// license text is in ATTRIBUTION.md.
// SPDX-License-Identifier: MIT
import { cn } from '@s4wave/web/style/utils.js'

import { toneDot, type ChipTone } from './tones.js'

// TableFilter is one chip: the rows it keeps, how many, and the tone of
// the status it stands for. A filter with no tone, such as All, has no dot.
export interface TableFilter {
  key: string
  label: string
  count?: number
  tone?: ChipTone
}

// TableFiltersProps are the chips and the one that is on.
export interface TableFiltersProps {
  filters: readonly TableFilter[]
  value: string
  // label names the chips for assistive technology, such as Filter tasks.
  label: string
  className?: string
  onChange: (key: string) => void
}

// TableFilters is a row of chips above a table, one of them on, each
// keeping the rows of one status. The owner filters the rows it passes the
// table, so the table's empty placeholder should say the filter hid them;
// TableFilters.tla holds that rule. The row scrolls sideways when it overflows.
export function TableFilters({
  filters,
  value,
  label,
  className,
  onChange,
}: TableFiltersProps) {
  return (
    <div
      role="group"
      aria-label={label}
      className={cn(
        'flex items-center gap-1 overflow-x-auto py-1 [scrollbar-width:none]',
        className,
      )}
    >
      {filters.map((f) => {
        const on = f.key === value
        return (
          <button
            key={f.key}
            type="button"
            aria-pressed={on}
            onClick={() => onChange(f.key)}
            className={cn(
              'focus-visible:outline-brand flex h-6.5 shrink-0 cursor-pointer items-center gap-1.5 rounded-full border px-2.5 text-xs font-medium transition-colors focus-visible:outline-2',
              on
                ? 'border-foreground/12 bg-foreground/8 text-foreground'
                : 'text-foreground-alt hover:bg-foreground/5 border-transparent',
            )}
          >
            {f.tone && (
              <span
                aria-hidden
                className={cn('size-1.5 rounded-full', toneDot[f.tone])}
              />
            )}
            {f.label}
            {f.count !== undefined && (
              <span
                className={cn(
                  'rounded px-1 text-[11px] tabular-nums',
                  on
                    ? 'bg-foreground/8 text-foreground-alt'
                    : 'text-foreground-alt/70',
                )}
              >
                {f.count}
              </span>
            )}
          </button>
        )
      })}
    </div>
  )
}
