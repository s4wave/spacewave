// @vitest-environment node
import { afterEach, expect, it, vi } from 'vitest'

import { ReloadEvent, ReloadRung } from '../../frontend/frontend.pb.js'
import {
  classifyVitePayload,
  flushPendingReloadEvent,
  formatReloadEventLine,
  persistPendingReloadEvent,
} from './reload-event.js'

afterEach(() => {
  vi.restoreAllMocks()
  delete (globalThis as { sessionStorage?: Storage }).sessionStorage
})

it('classifies CSS, JS, view-wrapper, full-reload, and error Vite payloads', () => {
  // Classify a stylesheet update delivered as a js-update by Vite.
  const cssEvent = classifyVitePayload(
    {
      type: 'update',
      updates: [
        {
          type: 'js-update',
          path: '/app/AppQuickstart.css',
          acceptedPath: '/app/AppQuickstart.css',
          timestamp: 1000,
        },
      ],
    },
    'sess1',
    1n,
    1025,
  )
  expect(cssEvent).toMatchObject({
    rung: ReloadRung.F0,
    savedFile: '/app/AppQuickstart.css',
    durationMs: 25n,
    sessionId: 'sess1',
    sequence: 1n,
  })
  expect(formatReloadEventLine(cssEvent!)).toBe(
    '[reload] F0 /app/AppQuickstart.css (25ms)',
  )

  // Classify a clean component module update as F1.
  const jsEvent = classifyVitePayload(
    {
      type: 'update',
      updates: [
        {
          type: 'js-update',
          path: '/app/Button.tsx',
          acceptedPath: '/app/Button.tsx',
          timestamp: 2000,
        },
      ],
    },
    'sess1',
    2n,
    2014,
  )
  expect(jsEvent?.rung).toBe(ReloadRung.F1)
  expect(jsEvent?.durationMs).toBe(14n)

  // Classify an update accepted by a generated view wrapper as F2 with cause.
  const viewEvent = classifyVitePayload(
    {
      type: 'update',
      updates: [
        {
          type: 'js-update',
          path: '/@bldr-view/app/App.tsx',
          acceptedPath: '/@bldr-view/app/App.tsx',
          firstInvalidatedBy: '/app/App.tsx',
          timestamp: 3000,
        },
      ],
    },
    'sess1',
    3n,
    3042,
  )
  expect(viewEvent).toMatchObject({
    rung: ReloadRung.F2,
    savedFile: '/app/App.tsx',
    cause: 'unaccepted update in /app/App.tsx',
    durationMs: 42n,
  })

  // Classify a full-reload payload as F4 with its triggering file.
  const fullReload = classifyVitePayload(
    { type: 'full-reload', triggeredBy: '/app/App.tsx' },
    'sess1',
    4n,
  )
  expect(fullReload).toMatchObject({
    rung: ReloadRung.F4,
    savedFile: '/app/App.tsx',
    cause: 'unaccepted update',
    replaced: ['document'],
  })

  // Classify a compilation error payload as ERROR that replaces nothing.
  const errorEvent = classifyVitePayload(
    {
      type: 'error',
      err: { message: 'Unexpected token', loc: { file: '/app/Broken.tsx' } },
    },
    'sess1',
    5n,
  )
  expect(errorEvent).toMatchObject({
    rung: ReloadRung.ERROR,
    savedFile: '/app/Broken.tsx',
    cause: 'Unexpected token',
  })
  expect(classifyVitePayload({ type: 'connected' })).toBeNull()
})

it('persists and flushes a document reload event across reload', () => {
  // Install an in-memory sessionStorage stub to simulate a document reload.
  const store = new Map<string, string>()
  globalThis.sessionStorage = {
    getItem: (key: string) => store.get(key) ?? null,
    setItem: (key: string, value: string) => {
      store.set(key, value)
    },
    removeItem: (key: string) => {
      store.delete(key)
    },
  } as unknown as Storage
  const info = vi.spyOn(console, 'info').mockImplementation(() => {})

  // Persist an F4 event and verify flush prints and clears it once.
  persistPendingReloadEvent(
    ReloadEvent.create({
      rung: ReloadRung.F4,
      savedFile: '/app/App.tsx',
      cause: 'unaccepted update',
      replaced: ['document'],
    }),
  )
  const flushed = flushPendingReloadEvent()
  expect(flushed).toMatchObject({
    rung: ReloadRung.F4,
    savedFile: '/app/App.tsx',
    cause: 'unaccepted update',
  })
  expect(info).toHaveBeenCalledWith(
    '[reload] previous document reload: [reload] F4 /app/App.tsx (unaccepted update)',
  )
  expect(flushPendingReloadEvent()).toBeNull()
})
