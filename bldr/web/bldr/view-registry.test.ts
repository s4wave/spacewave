// @vitest-environment node
import { afterEach, expect, it, vi } from 'vitest'

import {
  isViewHandle,
  listPublishedViews,
  publishView,
} from './view-registry.js'

afterEach(() => {
  delete globalThis.__bldrViewRegistry
})

it('publishes, updates, and notifies subscribers on a document view handle', () => {
  // First publication creates a generation-1 handle in the document registry.
  const first = { default: () => 'v1' }
  const handle = publishView('app/App.tsx', first)
  expect(isViewHandle(handle)).toBe(true)
  expect(isViewHandle({ default: () => 'snapshot' })).toBe(false)
  expect(handle.generation).toBe(1)
  expect(handle.getNamespace()).toBe(first)
  expect(listPublishedViews()).toEqual(['app/App.tsx'])

  // Publishing the same namespace instance does not bump generation.
  const listener = vi.fn()
  const unsubscribe = handle.subscribe(listener)
  publishView('app/App.tsx', first)
  expect(handle.generation).toBe(1)
  expect(listener).not.toHaveBeenCalled()

  // Publishing a new namespace instance increments generation and notifies listeners.
  const second = { default: () => 'v2' }
  const sameHandle = publishView('app/App.tsx', second)
  expect(sameHandle).toBe(handle)
  expect(handle.generation).toBe(2)
  expect(handle.getNamespace()).toBe(second)
  expect(listener).toHaveBeenCalledTimes(1)

  // Unsubscribing prevents further notifications.
  unsubscribe()
  publishView('app/App.tsx', { default: () => 'v3' })
  expect(handle.generation).toBe(3)
  expect(listener).toHaveBeenCalledTimes(1)
})
