import type { ReactNode } from 'react'

import { StaticContext } from './static-context.js'

// StaticProvider wraps children in static mode context.
export function StaticProvider({ children }: { children: ReactNode }) {
  return <StaticContext value={true}>{children}</StaticContext>
}
