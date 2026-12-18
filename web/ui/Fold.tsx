// Adapted from the height transitions of Beautiful UI's CredentialSetup and
// RecommendationCard (https://www.beautifului.dev/).
// Copyright (c) 2026 Shane Levine. Licensed under the MIT License; the full
// license text is in ATTRIBUTION.md.
// SPDX-License-Identifier: MIT
import type { ReactNode } from 'react'

import { cn } from '@s4wave/web/style/utils.js'

/**
 * Fold opens and closes its children to their own height. It animates the
 * grid row between 0fr and 1fr, so it needs no measurement, and a closed
 * fold is inert: its controls leave the tab order and assistive technology.
 * The children stay mounted, so what they hold outlives a close.
 */
export function Fold({
  open,
  className,
  children,
}: {
  open: boolean
  className?: string
  children: ReactNode
}) {
  return (
    <div
      inert={!open}
      className={cn(
        'grid transition-[grid-template-rows,opacity] duration-300 ease-[cubic-bezier(0.16,1,0.3,1)] motion-reduce:transition-none',
        open ? 'grid-rows-[1fr] opacity-100' : 'grid-rows-[0fr] opacity-0',
        className,
      )}
    >
      <div className="min-h-0 overflow-hidden">{children}</div>
    </div>
  )
}
