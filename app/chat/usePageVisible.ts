import { useSyncExternalStore } from 'react'

// subscribeVisibility calls the listener after each page visibility change.
function subscribeVisibility(listener: () => void): () => void {
  document.addEventListener('visibilitychange', listener)
  return () => document.removeEventListener('visibilitychange', listener)
}

// readPageVisible reports whether the page is on screen.
function readPageVisible(): boolean {
  return document.visibilityState === 'visible'
}

// usePageVisible reports whether the page is on screen, and follows the
// browser's visibility changes, so a view marks messages read only while the
// reader can see them. It reports false where there is no document.
export function usePageVisible(): boolean {
  return useSyncExternalStore(subscribeVisibility, readPageVisible, () => false)
}
