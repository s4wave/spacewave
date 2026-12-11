import type { ReactNode } from 'react'
import { LuRotateCw } from 'react-icons/lu'

import { DashboardButton } from '@s4wave/web/ui/DashboardButton.js'

// LensNote is one muted status line of an Inspector lens.
export function LensNote({ children }: { children: ReactNode }) {
  return (
    <p role="status" className="text-foreground-alt text-xs select-none">
      {children}
    </p>
  )
}

// LensFailure says a lens read failed and offers Retry.
export function LensFailure({
  children,
  onRetry,
}: {
  children: ReactNode
  onRetry: () => void
}) {
  return (
    <div className="flex items-center justify-between gap-3">
      <LensNote>{children}</LensNote>
      <DashboardButton
        icon={<LuRotateCw aria-hidden className="size-3.5" />}
        onClick={onRetry}
      >
        Retry
      </DashboardButton>
    </div>
  )
}
