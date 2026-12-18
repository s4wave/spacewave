// Adapted from the Shimmer atom Beautiful UI's components share
// (https://www.beautifului.dev).
// Copyright (c) 2026 Shane Levine. Licensed under the MIT License; the full
// license text is in ATTRIBUTION.md.
// SPDX-License-Identifier: MIT
import type { ReactNode } from 'react'

import { cn } from '@s4wave/web/style/utils.js'

/**
 * Shimmer is a label that pulses while the work it names is underway and
 * rests once it settles. The upstream sweeps a gradient across the text; the
 * theme keeps to flat colors, so this one pulses its opacity, and it holds
 * still for a reader who asked for reduced motion.
 */
export function Shimmer({
  active,
  className,
  children,
}: {
  active: boolean
  className?: string
  children: ReactNode
}) {
  return (
    <span
      className={cn(
        'whitespace-nowrap',
        active
          ? 'text-foreground motion-safe:animate-pulse'
          : 'text-foreground-alt',
        className,
      )}
    >
      {children}
    </span>
  )
}
