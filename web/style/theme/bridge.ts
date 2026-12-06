/**
 * Lightweight MessagePort theme bridge for sandboxed iframe viewers.
 *
 * Host side (`createThemeHostBridge`) pushes the initial ThemeSelection
 * snapshot immediately on attach and streams every subsequent host change.
 * Viewer side (`mountThemeViewerBridge`) applies incoming messages through
 * ThemeRevisionGate (last-writer-wins) and invokes `onReveal` once the first
 * valid snapshot has been applied.
 *
 * Conforms to web/style/theme/ThemeLifecycle.tla.
 */
import {
  ThemeRevisionGate,
  getThemeSelection,
  subscribeThemeSelection,
  type ThemeSelection,
} from './theme.js'

export const THEME_BRIDGE_MSG_TYPE = 'spacewave:theme-selection' as const

export interface ThemeBridgeMessage {
  type: typeof THEME_BRIDGE_MSG_TYPE
  selection: ThemeSelection
}

/**
 * createThemeHostBridge attaches to one viewer MessagePort, sends the current
 * ThemeSelection snapshot immediately, and forwards every future theme update.
 * Returns a cleanup function that unsubscribes and closes the port.
 */
export function createThemeHostBridge(port: MessagePort): () => void {
  const send = (selection: Readonly<ThemeSelection>) => {
    const msg: ThemeBridgeMessage = {
      type: THEME_BRIDGE_MSG_TYPE,
      selection: { ...selection },
    }
    port.postMessage(msg)
  }

  port.start?.()
  send(getThemeSelection())

  const unsubscribe = subscribeThemeSelection((next) => {
    send(next)
  })

  return () => {
    unsubscribe()
    port.close?.()
  }
}

export interface ThemeViewerBridgeOptions {
  root?: HTMLElement | null
  onReveal?: (selection: ThemeSelection) => void
}

/**
 * mountThemeViewerBridge listens on a viewer's MessagePort and applies valid,
 * monotonic ThemeSelection updates to `root` via ThemeRevisionGate.
 */
export function mountThemeViewerBridge(
  port: MessagePort,
  options: ThemeViewerBridgeOptions = {},
): { gate: ThemeRevisionGate; dispose: () => void } {
  const root =
    options.root ??
    (typeof document !== 'undefined' ? document.documentElement : null)
  const gate = new ThemeRevisionGate()

  const onMessage = (event: MessageEvent<unknown>) => {
    const data = event.data as Partial<ThemeBridgeMessage> | null
    if (!data || data.type !== THEME_BRIDGE_MSG_TYPE || !data.selection) return
    const wasRevealed = gate.isRevealed
    const result = gate.apply(data.selection, root)
    if (result.applied && !wasRevealed) {
      options.onReveal?.(data.selection)
    }
  }

  port.addEventListener('message', onMessage)
  port.start?.()

  return {
    gate,
    dispose: () => {
      port.removeEventListener('message', onMessage)
      gate.reset()
      port.close?.()
    },
  }
}
