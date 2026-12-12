import { useEffect, useState } from 'react'

import { cn } from '@s4wave/web/style/utils.js'

import { useKeyDispatcherState } from './key-dispatcher-context.js'
import { Shortcut } from './Shortcut.js'

/**
 * WhichKeyPanel lists what the next key does while KeyDispatcher is partway
 * through a key sequence, after the person's chosen delay.
 *
 * It is also the chooser for a key two commands share: it opens at once,
 * without the delay, because the person pressed a key and is waiting.
 */
export function WhichKeyPanel() {
  const state = useKeyDispatcherState()
  const isPrefix = state.mode === 'prefix'
  const delayMs = state.chooser ? 0 : state.whichKeyDelayMs
  const delayKey = isPrefix ? `${state.mode}:${delayMs}` : null
  const [shownDelayKey, setShownDelayKey] = useState<string | null>(null)

  useEffect(() => {
    if (delayKey === null || delayMs <= 0) return
    const timeout = window.setTimeout(() => {
      setShownDelayKey(delayKey)
    }, delayMs)
    return () => {
      window.clearTimeout(timeout)
    }
  }, [delayKey, delayMs])

  const visible = isPrefix && (delayMs <= 0 || shownDelayKey === delayKey)
  if (!visible) return null
  const query = state.query ?? ''
  const selectedIndex = state.selectedIndex ?? 0
  const count = new Set(
    state.continuations.map((continuation) => continuation.commandId),
  ).size

  return (
    <>
      <div className="bg-background/30 pointer-events-none fixed inset-0 z-40 backdrop-blur-xs" />
      <section
        aria-label={
          state.chooser ? 'Commands that share this key' : 'Next keys'
        }
        className="border-foreground/10 bg-background-card/95 pointer-events-auto fixed right-0 bottom-0 left-0 z-50 border-t px-4 py-3 shadow-none"
      >
        <div className="mx-auto w-full max-w-3xl">
          <div className="mb-2 flex flex-wrap items-center gap-x-3 gap-y-1">
            <Shortcut steps={state.activePath} className="shrink-0" />
            <p
              role="status"
              className="text-foreground min-w-0 flex-1 truncate text-sm"
            >
              {query ? (
                <>
                  Filter: <span className="font-medium">{query}</span>
                </>
              ) : state.chooser ? (
                `${count} commands use this key. Pick one.`
              ) : (
                'Press the next key, or type a command name.'
              )}
            </p>
            <p className="text-foreground-alt shrink-0 text-xs">
              ↑↓ to move, Enter to run, Esc to cancel
            </p>
          </div>
          <div
            aria-label={state.chooser ? 'Commands' : 'Next keys'}
            className="max-h-72 overflow-y-auto"
            role="listbox"
          >
            {state.continuations.map((continuation, index) => {
              const remainingKeys =
                continuation.remainingKeys ??
                (continuation.key ? [continuation.key] : [])
              return (
                <div
                  aria-selected={index === selectedIndex}
                  key={`${continuation.key}:${continuation.commandId ?? 'branch'}`}
                  className={cn(
                    'border-foreground/6 flex min-h-9 min-w-0 items-center gap-3 border-l px-3 py-1.5',
                    index === selectedIndex &&
                      'border-brand bg-brand/10 text-foreground',
                  )}
                  role="option"
                >
                  {remainingKeys.length > 0 && (
                    <Shortcut
                      steps={remainingKeys}
                      className="min-w-24 shrink-0"
                    />
                  )}
                  <span className="text-foreground min-w-0 flex-1 truncate text-sm">
                    {continuation.label ??
                      continuation.commandId ??
                      'More commands'}
                  </span>
                </div>
              )
            })}
            {state.continuations.length === 0 && (
              <p className="text-foreground-alt px-3 py-4 text-sm">
                No command matches “{query}”.
              </p>
            )}
          </div>
        </div>
      </section>
    </>
  )
}
