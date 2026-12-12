import { useEffect, useRef, type ReactNode } from 'react'

import { useShellTabs } from '@s4wave/app/shell-tab-context.js'

import {
  CliTerminalSessionContext,
  CliTerminalSessionRegistry,
} from './cli-terminal-session-context.js'

// CliTerminalSessionProvider retains each tab's CLI stream across pane
// remounts.
// Closing the tab or navigating away releases its stream.
export function CliTerminalSessionProvider({
  children,
}: {
  children: ReactNode
}) {
  const { tabs } = useShellTabs()
  const registryRef = useRef<CliTerminalSessionRegistry | null>(null)
  if (!registryRef.current) {
    registryRef.current = new CliTerminalSessionRegistry()
  }
  useEffect(() => {
    registryRef.current?.retain(tabs)
  }, [tabs])
  useEffect(() => {
    const registry = registryRef.current
    return () => registry?.dispose()
  }, [])
  return (
    <CliTerminalSessionContext.Provider value={registryRef.current}>
      {children}
    </CliTerminalSessionContext.Provider>
  )
}
