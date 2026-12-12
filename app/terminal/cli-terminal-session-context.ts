import { createContext, use, useMemo } from 'react'

import { useTabId } from '@s4wave/app/shell-tab-context.js'
import type { ShellTab } from '@s4wave/app/shell-tab.js'

import type { TerminalPaneConnector } from './TerminalPane.js'
import { CliTerminalSession } from './CliTerminalSession.js'

export class CliTerminalSessionRegistry {
  readonly #sessions = new Map<
    string,
    { sessionIndex: number; session: CliTerminalSession }
  >()

  get(tabId: string, sessionIndex: number, connect: TerminalPaneConnector) {
    const existing = this.#sessions.get(tabId)
    if (existing?.sessionIndex === sessionIndex && !existing.session.ended) {
      return existing.session
    }
    existing?.session.dispose()
    const session = new CliTerminalSession(connect)
    this.#sessions.set(tabId, { sessionIndex, session })
    return session
  }

  retain(tabs: ShellTab[]) {
    const paths = new Map(tabs.map((tab) => [tab.id, tab.path]))
    for (const [tabId, { sessionIndex, session }] of this.#sessions) {
      if (paths.get(tabId) === `/u/${sessionIndex}/settings/cli/terminal`)
        continue
      session.dispose()
      this.#sessions.delete(tabId)
    }
  }

  dispose() {
    for (const { session } of this.#sessions.values()) {
      session.dispose()
    }
    this.#sessions.clear()
  }
}

export const CliTerminalSessionContext =
  createContext<CliTerminalSessionRegistry | null>(null)

// useCliTerminalSession returns the persistent connector for the current shell tab.
export function useCliTerminalSession(
  sessionIndex: number,
  connect: TerminalPaneConnector,
): TerminalPaneConnector {
  const tabId = useTabId()
  const registry = use(CliTerminalSessionContext)
  if (!registry || !tabId) {
    throw new Error('A shell tab and CliTerminalSessionProvider are required')
  }
  return useMemo(
    () => (frames, signal) =>
      registry.get(tabId, sessionIndex, connect).attach(frames, signal),
    [connect, registry, sessionIndex, tabId],
  )
}
