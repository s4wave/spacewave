import { isDesktop } from '@aptre/bldr'
import { useSyncExternalStore } from 'react'
import { LuArrowLeft, LuArrowRight } from 'react-icons/lu'

import {
  useAppNavigation,
  type AppHistory,
} from '@s4wave/web/sdk/app/environment.js'

// buttonClass matches the menu triggers on the same header row.
const buttonClass =
  'rounded-menu-button text-topbar-button-text hover:text-topbar-button-text-hi hover:bg-pulldown-hover focus-visible:ring-ui-outline-active flex h-5 w-6 items-center justify-center transition-colors focus-visible:ring-1 focus-visible:outline-none disabled:cursor-default disabled:opacity-40 disabled:hover:bg-transparent'

/**
 * ShellHistoryButtons renders back and forward for the desktop app, which has
 * no browser toolbar. It walks the same window history the browser's buttons
 * do, and renders nothing in a browser or in an embedded app without one.
 */
export function ShellHistoryButtons() {
  const navigation = useAppNavigation()
  if (!isDesktop || !navigation.history) return null
  return (
    <ShellHistoryButtonPair
      history={navigation.history}
      subscribe={navigation.subscribe}
    />
  )
}

function ShellHistoryButtonPair({
  history,
  subscribe,
}: {
  history: AppHistory
  subscribe: (listener: () => void) => () => void
}) {
  // Every traversal and push fires hashchange or popstate, so availability
  // is re-read on the navigation subscription.
  const canGoBack = useSyncExternalStore(subscribe, history.canGoBack)
  const canGoForward = useSyncExternalStore(subscribe, history.canGoForward)

  return (
    <div
      role="group"
      aria-label="History"
      className="shell-history-buttons flex items-center gap-px"
    >
      <button
        type="button"
        className={buttonClass}
        aria-label="Back"
        title="Back"
        disabled={!canGoBack}
        onClick={history.back}
      >
        <LuArrowLeft className="size-3.5" />
      </button>
      <button
        type="button"
        className={buttonClass}
        aria-label="Forward"
        title="Forward"
        disabled={!canGoForward}
        onClick={history.forward}
      >
        <LuArrowRight className="size-3.5" />
      </button>
    </div>
  )
}
