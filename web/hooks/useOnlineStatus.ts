import { useSyncExternalStore } from 'react'

// subscribeOnline follows the window's online and offline events.
function subscribeOnline(listener: () => void) {
  window.addEventListener('online', listener)
  window.addEventListener('offline', listener)
  return () => {
    window.removeEventListener('online', listener)
    window.removeEventListener('offline', listener)
  }
}

// getOnline reads whether the browser reports a network connection.
function getOnline() {
  return navigator.onLine
}

// useOnlineStatus reports whether the browser has a network connection, and
// follows its changes. It reports true where there is no window, so a server
// render shows the online actions.
export function useOnlineStatus(): boolean {
  return useSyncExternalStore(subscribeOnline, getOnline, () => true)
}
