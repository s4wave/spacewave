// @vitest-environment node
import { pushable } from 'it-pushable'
import { afterEach, expect, it, vi } from 'vitest'

import { Event, ReloadRung, Session } from '../../frontend/frontend.pb.js'
import type { SendRequest } from '../../frontend/frontend.pb.js'
import {
  registerFacade,
  resetFacadeRegistryForTest,
} from './facade-registry.js'
import { FrontendResource } from './frontend.js'
import { publishShim, publishView } from './view-registry.js'

afterEach(() => {
  vi.useRealTimers()
  vi.restoreAllMocks()
  delete globalThis.__bldrViewRegistry
  delete globalThis.__bldrShimRegistry
  delete globalThis.__bldrLastChangedShim
  resetFacadeRegistryForTest()
})

/** snapshot supplies the ordered compiler capability at attachment time. */
function snapshot(id = 'recovery', sequence = 0n): Event {
  return Event.create({
    session: Session.create({
      id,
      routePrefix: `/b/fe/${id}/`,
      entrypoints: ['App.tsx'],
    }),
    sequence,
  })
}

it('resumes a dropped stream without replacing the unchanged compiler', async () => {
  // Control only the stream interruption and retain the real resource and
  // retry.
  vi.useFakeTimers()
  vi.spyOn(console, 'debug').mockImplementation(() => {})
  const streams = [
    pushable<Event>({ objectMode: true }),
    pushable<Event>({ objectMode: true }),
  ]
  const watch = vi.fn((_request, signal?: AbortSignal) => {
    const stream = streams[watch.mock.calls.length - 1]!
    signal?.addEventListener('abort', () => stream.end(), { once: true })
    return stream
  })
  const invalidated = vi.fn()
  const frontend = new FrontendResource(
    { Watch: watch, Send: async () => ({}) },
    invalidated,
  )
  try {
    // An ordered update is accepted before the connection drops.
    streams[0]!.push(snapshot())
    await frontend.getSession()
    const received: unknown[] = []
    const delivered = Promise.withResolvers<void>()
    await frontend.connect({
      onMessage(payload) {
        received.push(payload)
        if ((payload as { type: string }).type === 'update') delivered.resolve()
      },
    })
    streams[0]!.push(
      Event.create({
        sequence: 1n,
        payload: '{"type":"custom","event":"before"}',
      }),
    )
    streams[0]!.end(new Error('connection dropped'))
    await vi.advanceTimersByTimeAsync(500)

    // The matching snapshot resumes delivery through the existing Vite handlers.
    expect(watch).toHaveBeenCalledTimes(2)
    streams[1]!.push(snapshot('recovery', 1n))
    streams[1]!.push(
      Event.create({ sequence: 2n, payload: '{"type":"update","updates":[]}' }),
    )
    await delivered.promise
    expect(received).toEqual([
      { type: 'connected' },
      { type: 'custom', event: 'before' },
      { type: 'update', updates: [] },
    ])
    expect(invalidated).not.toHaveBeenCalled()
    expect(globalThis.__bldrFrontends?.get('recovery')).toBe(frontend)
  } finally {
    frontend.release()
  }
})

it('rebinds facades and resyncs in place after session replacement on reconnection', async () => {
  // Attach to an admitted graph before interrupting its stream.
  vi.useFakeTimers()
  vi.spyOn(console, 'debug').mockImplementation(() => {})
  vi.spyOn(console, 'info').mockImplementation(() => {})
  const streams = [
    pushable<Event>({ objectMode: true }),
    pushable<Event>({ objectMode: true }),
  ]
  const watch = vi.fn((_request, signal?: AbortSignal) => {
    const stream = streams[watch.mock.calls.length - 1]!
    signal?.addEventListener('abort', () => stream.end(), { once: true })
    return stream
  })
  const invalidated = vi.fn()
  const sent: SendRequest[] = []
  let reboundValue = 'v1'
  registerFacade(
    '@bldr-web-pkg/@s4wave/web/theme.mjs',
    ['useTheme', 'default'],
    (next) => {
      reboundValue = next.useTheme as string
    },
  )
  const imported: string[] = []
  const frontend = new FrontendResource(
    {
      Watch: watch,
      Send: async (req) => {
        sent.push(req)
        return {}
      },
    },
    invalidated,
    true,
    async (url) => {
      imported.push(url)
      if (url.includes('@bldr-web-pkg/@s4wave/web/theme.mjs')) {
        return { useTheme: 'v2', default: 'v2' }
      }
      return {}
    },
  )
  try {
    streams[0]!.push(snapshot())
    await frontend.getSession()
    streams[0]!.end()
    await vi.advanceTimersByTimeAsync(500)

    // A new session ID rebinds facades and resyncs in place at rung F3.
    streams[1]!.push(snapshot('replacement', 0n))
    await vi.advanceTimersByTimeAsync(50)
    expect(invalidated).not.toHaveBeenCalled()
    expect(reboundValue).toBe('v2')
    expect((await frontend.getSession()).id).toBe('replacement')
    expect(globalThis.__bldrFrontends?.has('recovery')).toBe(false)
    expect(globalThis.__bldrFrontends?.get('replacement')).toBe(frontend)
    const f3 = sent.find((req) => req.reloadEvent?.rung === ReloadRung.F3)
    expect(f3?.reloadEvent?.cause).toBe('new session')
    expect(
      imported.some((url) =>
        url.startsWith('/b/fe/replacement/@bldr-web-pkg/@s4wave/web/theme.mjs'),
      ),
    ).toBe(true)
  } finally {
    frontend.release()
  }
})

it('resyncs in place on missed updates or a gap, remounting only edited views', async () => {
  // Register one edited view and one untouched sibling view in the document registry.
  vi.useFakeTimers()
  vi.spyOn(console, 'debug').mockImplementation(() => {})
  vi.spyOn(console, 'info').mockImplementation(() => {})
  const editedV1 = { default: () => 'v1' }
  const editedV2 = { default: () => 'v2' }
  const siblingV1 = { default: () => 'sibling' }
  const editedHandle = publishView('Edited.tsx', editedV1)
  const siblingHandle = publishView('Sibling.tsx', siblingV1)

  const streams = [
    pushable<Event>({ objectMode: true }),
    pushable<Event>({ objectMode: true }),
  ]
  const watch = vi.fn((_request, signal?: AbortSignal) => {
    const stream = streams[watch.mock.calls.length - 1]!
    signal?.addEventListener('abort', () => stream.end(), { once: true })
    return stream
  })
  const sent: SendRequest[] = []
  const invalidated = vi.fn()
  const imported: string[] = []
  const frontend = new FrontendResource(
    {
      Watch: watch,
      Send: async (req) => {
        sent.push(req)
        return {}
      },
    },
    invalidated,
    true,
    async (url) => {
      imported.push(url)
      if (url.includes('@bldr-view/Edited.tsx')) {
        publishView('Edited.tsx', editedV2)
      } else if (url.includes('@bldr-view/Sibling.tsx')) {
        publishView('Sibling.tsx', siblingV1)
      }
      return {}
    },
  )
  try {
    // Attach and trigger a sequence gap on the live stream.
    streams[0]!.push(snapshot('recovery', 0n))
    await frontend.getSession()
    await frontend.connect({ onMessage: () => {} })
    streams[0]!.push(Event.create({ sequence: 3n, payload: '{"type":"update"}' }))
    await vi.advanceTimersByTimeAsync(500)

    // Reconnect snapshot catches up and triggers graph resync at rung F3.
    expect(watch).toHaveBeenCalledTimes(2)
    streams[1]!.push(snapshot('recovery', 3n))
    await vi.advanceTimersByTimeAsync(50)

    expect(invalidated).not.toHaveBeenCalled()
    expect(editedHandle.generation).toBe(2)
    expect(editedHandle.getNamespace()).toBe(editedV2)
    expect(siblingHandle.generation).toBe(1)
    expect(imported.some((u) => u.includes('@bldr-view/Edited.tsx?t='))).toBe(
      true,
    )
    const f3 = sent.find((r) => r.reloadEvent?.rung === ReloadRung.F3)
    expect(f3?.reloadEvent?.cause).toBe('lost updates')
  } finally {
    frontend.release()
  }
})

it('reloads the document when a shared package shim changes during resync', async () => {
  // Publish a shared-package shim before a missed-update reconnect.
  vi.useFakeTimers()
  vi.spyOn(console, 'debug').mockImplementation(() => {})
  vi.spyOn(console, 'info').mockImplementation(() => {})
  publishShim('@bldr-web-pkg/@s4wave/web/ui.mjs', { a: 1 })

  const streams = [
    pushable<Event>({ objectMode: true }),
    pushable<Event>({ objectMode: true }),
  ]
  const watch = vi.fn((_request, signal?: AbortSignal) => {
    const stream = streams[watch.mock.calls.length - 1]!
    signal?.addEventListener('abort', () => stream.end(), { once: true })
    return stream
  })
  const invalidated = Promise.withResolvers<Error>()
  const frontend = new FrontendResource(
    { Watch: watch, Send: async () => ({}) },
    invalidated.resolve,
    true,
    async (url) => {
      if (url.includes('@bldr-web-pkg/@s4wave/web/ui.mjs')) {
        publishShim('@bldr-web-pkg/@s4wave/web/ui.mjs', { a: 2 })
      }
      return {}
    },
  )
  try {
    streams[0]!.push(snapshot('recovery', 0n))
    await frontend.getSession()
    streams[0]!.end()
    await vi.advanceTimersByTimeAsync(500)
    streams[1]!.push(snapshot('recovery', 2n))
    expect((await invalidated.promise).message).toContain(
      'shared package shim changed',
    )
  } finally {
    frontend.release()
  }
})

it('applies entrypoint list updates in place without reloading', async () => {
  // Attach and deliver an ordered entrypoint update event in the same session.
  vi.spyOn(console, 'info').mockImplementation(() => {})
  const stream = pushable<Event>({ objectMode: true })
  const sent: SendRequest[] = []
  const invalidated = vi.fn()
  const frontend = new FrontendResource(
    {
      Watch: (_request, signal) => {
        signal?.addEventListener('abort', () => stream.end(), { once: true })
        return stream
      },
      Send: async (req) => {
        sent.push(req)
        return {}
      },
    },
    invalidated,
  )
  try {
    stream.push(snapshot('recovery', 0n))
    await frontend.getSession()
    stream.push(
      Event.create({
        sequence: 1n,
        entrypoints: ['App.tsx', 'Viewer.tsx'],
      }),
    )
    await new Promise((resolve) => setTimeout(resolve, 20))
    expect(invalidated).not.toHaveBeenCalled()
    expect((await frontend.getSession()).entrypoints).toEqual([
      'App.tsx',
      'Viewer.tsx',
    ])
    const ev = sent.find(
      (r) => r.reloadEvent?.rung === ReloadRung.ENTRYPOINT_UPDATE,
    )
    expect(ev?.reloadEvent?.replaced).toEqual(['App.tsx', 'Viewer.tsx'])
  } finally {
    frontend.release()
  }
})

it('releases a pending attachment and cancels reconnect work', async () => {
  // Release before readiness so both waiters and the stream are canceled.
  vi.useFakeTimers()
  const stream = pushable<Event>({ objectMode: true })
  let signal: AbortSignal | undefined
  const watch = vi.fn((_request, current?: AbortSignal) => {
    signal = current
    current?.addEventListener('abort', () => stream.end(), { once: true })
    return stream
  })
  const invalidated = vi.fn()
  const frontend = new FrontendResource(
    { Watch: watch, Send: async () => ({}) },
    invalidated,
  )

  // Wait for the initial attempt, then release its unresolved admission.
  const waiting = frontend.getSession()
  await vi.advanceTimersByTimeAsync(0)
  frontend.release()
  await expect(waiting).rejects.toThrow('attachment closed')

  // Advancing the existing retry clock cannot resurrect a released resource.
  await vi.advanceTimersByTimeAsync(5000)
  expect(signal?.aborted).toBe(true)
  expect(watch).toHaveBeenCalledTimes(1)
  expect(invalidated).not.toHaveBeenCalled()
})

it('reports typed reload events over Send for CSS, JS, error, and full-reload', async () => {
  // Capture outbound Send calls and silence console output during the test.
  vi.spyOn(console, 'info').mockImplementation(() => {})
  vi.spyOn(console, 'error').mockImplementation(() => {})
  const stream = pushable<Event>({ objectMode: true })
  const sent: SendRequest[] = []
  const invalidated = vi.fn()
  const frontend = new FrontendResource(
    {
      Watch: (_request, signal) => {
        signal?.addEventListener('abort', () => stream.end(), { once: true })
        return stream
      },
      Send: async (request) => {
        sent.push(request)
        return {}
      },
    },
    invalidated,
  )
  try {
    // Attach Vite's client handler and stream CSS, JS, error, and full-reload payloads.
    stream.push(snapshot('events', 0n))
    await frontend.getSession()
    await frontend.connect({ onMessage: () => {} })

    stream.push(
      Event.create({
        sequence: 1n,
        payload: JSON.stringify({
          type: 'update',
          updates: [
            {
              type: 'js-update',
              path: '/app/App.css',
              acceptedPath: '/app/App.css',
              timestamp: Date.now() - 5,
            },
          ],
        }),
      }),
    )
    stream.push(
      Event.create({
        sequence: 2n,
        payload: JSON.stringify({
          type: 'update',
          updates: [
            {
              type: 'js-update',
              path: '/app/Card.tsx',
              acceptedPath: '/app/Card.tsx',
              timestamp: Date.now() - 5,
            },
          ],
        }),
      }),
    )
    stream.push(
      Event.create({
        sequence: 3n,
        payload: JSON.stringify({
          type: 'error',
          err: { message: 'syntax error', loc: { file: '/app/Card.tsx' } },
        }),
      }),
    )
    stream.push(
      Event.create({
        sequence: 4n,
        payload: JSON.stringify({
          type: 'full-reload',
          triggeredBy: '/app/App.tsx',
        }),
      }),
    )
    await new Promise((resolve) => setTimeout(resolve, 20))

    // Verify all four reactions reported their expected rungs and files.
    const events = sent
      .map((req) => req.reloadEvent)
      .filter((ev): ev is NonNullable<typeof ev> => !!ev)
    expect(events.map((ev) => ev.rung)).toEqual([
      ReloadRung.F0,
      ReloadRung.F1,
      ReloadRung.ERROR,
      ReloadRung.F4,
    ])
    expect(events[3]?.savedFile).toBe('/app/App.tsx')
    expect(events[3]?.cause).toBe('unaccepted update')
  } finally {
    frontend.release()
  }
})
