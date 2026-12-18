// Adapted from the status pills of Beautiful UI's FilterTable
// (https://www.beautifului.dev/#filter-table).
// Copyright (c) 2026 Shane Levine. Licensed under the MIT License; the full
// license text is in ATTRIBUTION.md.
// SPDX-License-Identifier: MIT
import type { ReactNode } from 'react'

import { cn } from '@s4wave/web/style/utils.js'

import { toneChip, type ChipTone } from './tones.js'

// StatusChipProps are a status's words and the tone they carry.
export interface StatusChipProps {
  tone?: ChipTone
  className?: string
  children: ReactNode
}

// StatusChip is a record's status as a tinted chip, such as a table cell's
// To do or Completed. It is text, so the tone only repeats what it says.
export function StatusChip({
  tone = 'neutral',
  className,
  children,
}: StatusChipProps) {
  return (
    <span
      className={cn(
        'inline-flex h-5 shrink-0 items-center rounded-md border px-1.5 text-xs font-medium whitespace-nowrap',
        toneChip[tone],
        className,
      )}
    >
      {children}
    </span>
  )
}
