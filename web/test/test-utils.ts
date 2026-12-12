// Re-export common testing utilities for convenience
export { cleanup, render } from '@testing-library/react'
export { vi, describe, it, expect, beforeEach, afterEach } from 'vitest'

/**
 * cleanupBrowserTest provides common beforeEach setup for e2e tests that
 * clears state between tests.
 *
 * Clears localStorage, resets URL hash, and runs cleanup.
 * This pattern is repeated in App.e2e.test, ShellFlexLayout.e2e.test,
 * TabDragOverlay.e2e.test, PrerenderedApp.e2e.test, and UserStory.e2e.test.
 */
export function cleanupBrowserTest(cleanup: () => void | Promise<void>) {
  void cleanup()
  localStorage.clear()
  window.location.hash = ''
}
