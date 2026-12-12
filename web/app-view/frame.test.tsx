import { act, useState } from 'react'
import { createRoot } from 'react-dom/client'
import { describe, expect, it, vi } from 'vitest'

;(
  globalThis as unknown as { IS_REACT_ACT_ENVIRONMENT?: boolean }
).IS_REACT_ACT_ENVIRONMENT = true

// flushMicrotasks yields several microtask turns so async iterators and mutations settle.
async function flushMicrotasks(): Promise<void> {
  for (let i = 0; i < 6; i += 1) {
    await Promise.resolve()
  }
}

import type { Resource } from '@aptre/bldr-sdk/hooks/useResource.js'
import { defineApp, z } from '../../sdk/app/index.js'
import type { AppSource } from '../../sdk/sync/app.js'
import { SyncError } from '../../sdk/sync/errors.js'
import type { LiveQuerySnapshot } from '../../sdk/sync/query.js'
import type { Schema } from '../../sdk/sync/schema.js'
import {
  Button,
  EmptyState,
  Page,
  SearchBox,
} from '../../packages/ui/src/index.js'
import {
  defineView,
  useMutation,
  useQuery,
  useRefreshing,
  useRows,
  withViewStyle,
} from './index.js'

const colorsApp = defineApp({
  id: 'colors/votes',
  version: 1,
  title: 'Color votes',
  description: 'Choose a color and vote together.',
  icon: 'palette',
  collections: {
    colors: z.object({
      name: z.string().min(1),
      hex: z.string().regex(/^#[0-9a-fA-F]{6}$/),
      likes: z.number().int().nonnegative(),
    }),
  },
})
  .mutation('seed', async ({ colors }) => {
    await colors.putIfAbsent('blue', {
      name: 'Ocean blue',
      hex: '#247ac5',
      likes: 0,
    })
  })
  .mutation(
    'like',
    z.object({ id: z.string().min(1) }),
    async ({ colors }, { id }) => {
      const color = await colors.update(id, (c) => ({
        ...c,
        likes: c.likes + 1,
      }))
      return color.likes
    },
  )
  .query(
    'ranked',
    z.object({ search: z.string() }),
    async ({ colors }, { search }) => {
      const rows = await colors.all()
      return rows.filter(({ value }) =>
        value.name.toLowerCase().includes(search.toLowerCase()),
      )
    },
  )
  .create('colors', 'seed')

interface StreamController<R> {
  readonly name: string
  readonly args: unknown
  readonly signal: AbortSignal | undefined
  aborted: boolean
  emit(update: LiveQuerySnapshot<R>): void
}

// createControllableSource creates a mock AppSource whose watch streams and mutations tests drive explicitly.
function createControllableSource() {
  const streams: StreamController<unknown>[] = []
  const mutates: { name: string; input: unknown; requestId?: string }[] = []
  let mutateImpl: (
    name: string,
    input: unknown,
    requestId?: string,
  ) => Promise<unknown> = async () => 1

  const source: AppSource<Schema> = {
    collection: () => {
      throw new Error('Use watch or mutate on mock source')
    },
    mutate: async (name, input, options) => {
      mutates.push({ name, input, requestId: options?.requestId })
      return mutateImpl(name, input, options?.requestId)
    },
    watch: (definition, args, signal) => {
      const queue: LiveQuerySnapshot<unknown>[] = []
      let wake: (() => void) | null = null
      const controller: StreamController<unknown> = {
        name: definition.name,
        args,
        signal,
        aborted: false,
        emit(update) {
          queue.push(update)
          const resolve = wake
          wake = null
          resolve?.()
        },
      }
      signal?.addEventListener(
        'abort',
        () => {
          controller.aborted = true
          const resolve = wake
          wake = null
          resolve?.()
        },
        { once: true },
      )
      streams.push(controller)

      return {
        async *[Symbol.asyncIterator]() {
          while (!signal?.aborted) {
            if (queue.length > 0) {
              yield queue.shift()!
              continue
            }
            await new Promise<void>((resolve) => {
              wake = resolve
            })
          }
        },
      } as AsyncIterable<LiveQuerySnapshot<never>>
    },
  }

  return {
    source,
    streams,
    mutates,
    setMutateImpl(
      fn: (
        name: string,
        input: unknown,
        requestId?: string,
      ) => Promise<unknown>,
    ) {
      mutateImpl = fn
    },
  }
}

describe('SpaceAppFrame and hooks', () => {
  it('shows loading then content, deduplicates shared queries, and closes all streams on unmount', async () => {
    // Wire a view with three hooks asking the same question and one useRows hook.
    const mock = createControllableSource()
    const View = defineView(colorsApp, function SharedView() {
      const a = useQuery(colorsApp, 'ranked', { search: '' })
      const b = useQuery(colorsApp, 'ranked', { search: '' })
      const c = useQuery(colorsApp, 'ranked', { search: '' })
      const rows = useRows(colorsApp, 'colors')
      return (
        <Page title="Color votes">
          <div>{`${a.length}/${b.length}/${c.length}/${rows.length}`}</div>
        </Page>
      )
    })

    const resource: Resource<AppSource<Schema>> = {
      value: mock.source,
      loading: false,
      error: null,
      retry: () => {},
    }
    const container = document.createElement('div')
    document.body.appendChild(container)
    const root = createRoot(container)
    try {
      // First render suspends and displays the frame's Loading placeholder.
      await act(async () => {
        root.render(
          <View
            objectInfo={null}
            worldState={null}
            sourceOverride={resource}
          />,
        )
      })
      expect(container.textContent).toContain('Loading')
      expect(mock.streams.filter((s) => s.name === 'ranked')).toHaveLength(1)

      // Deliver initial rows for ranked and __rows:colors.
      const row = {
        key: 'blue',
        value: { name: 'Ocean blue', hex: '#247ac5', likes: 0 },
      }
      await act(async () => {
        mock.streams
          .find((s) => s.name === 'ranked')!
          .emit({ status: 'current', seqno: 1n, value: [row] })
      })
      await act(async () => {
        mock.streams
          .find((s) => s.name === '__rows:colors')!
          .emit({ status: 'current', seqno: 1n, value: [row] })
      })

      // Three hooks asking one question opened only one ranked watch stream.
      expect(container.textContent).toContain('1/1/1/1')
      expect(mock.streams.filter((s) => s.name === 'ranked')).toHaveLength(1)
    } finally {
      await act(async () => root.unmount())
      container.remove()
    }

    // Closing the pane closes every open stream.
    expect(mock.streams.every((s) => s.aborted)).toBe(true)
  })

  it('closes streams from abandoned renders without any timer', async () => {
    // Render a search view whose first query resolves, then type "a" and "ab" before "a" arrives.
    const mock = createControllableSource()
    let setSearchExternal!: (v: string) => void
    const View = defineView(colorsApp, function AbandonSearchView() {
      const [search, setSearch] = useState('')
      setSearchExternal = setSearch
      const rows = useQuery(colorsApp, 'ranked', { search })
      return <div>{`count:${rows.length}`}</div>
    })

    const resource: Resource<AppSource<Schema>> = {
      value: mock.source,
      loading: false,
      error: null,
      retry: () => {},
    }
    const container = document.createElement('div')
    document.body.appendChild(container)
    const root = createRoot(container)
    try {
      await act(async () => {
        root.render(
          <View
            objectInfo={null}
            worldState={null}
            sourceOverride={resource}
          />,
        )
      })
      await act(async () => {
        mock.streams[0]!.emit({ status: 'current', seqno: 1n, value: [] })
        await flushMicrotasks()
      })
      expect(container.textContent).toContain('count:0')

      // Type "a": opens stream[1] in a deferred render that suspends without resolving.
      await act(async () => {
        setSearchExternal('a')
        await flushMicrotasks()
      })
      expect(mock.streams).toHaveLength(2)
      expect(mock.streams[1]!.aborted).toBe(false)

      // Type "ab" before "a" resolves: React abandons "a" and stream[1] closes immediately.
      await act(async () => {
        setSearchExternal('ab')
        await flushMicrotasks()
      })
      expect(mock.streams).toHaveLength(3)
      expect(mock.streams[1]!.aborted).toBe(true)
      expect(mock.streams[2]!.aborted).toBe(false)
    } finally {
      await act(async () => root.unmount())
      container.remove()
    }
    expect(mock.streams.every((s) => s.aborted)).toBe(true)
  })

  it('keeps previous rows visible while catching up on search and exposes useRefreshing', async () => {
    // Render a colors search view that displays useRefreshing alongside rows.
    const mock = createControllableSource()
    let setSearchExternal!: (v: string) => void
    const View = defineView(colorsApp, function SearchView() {
      const [search, setSearch] = useState('')
      setSearchExternal = setSearch
      const rows = useQuery(colorsApp, 'ranked', { search })
      const refreshing = useRefreshing()
      return (
        <Page title="Color votes">
          <SearchBox label="Find a color" value={search} onChange={setSearch} />
          <div data-testid="refreshing">{String(refreshing)}</div>
          {rows.map(({ key, value }) => (
            <div key={key}>{value.name}</div>
          ))}
          {rows.length === 0 ? (
            <EmptyState title="No matching colors." />
          ) : null}
        </Page>
      )
    })

    const resource: Resource<AppSource<Schema>> = {
      value: mock.source,
      loading: false,
      error: null,
      retry: () => {},
    }
    const container = document.createElement('div')
    document.body.appendChild(container)
    const root = createRoot(container)
    try {
      await act(async () => {
        root.render(
          <View
            objectInfo={null}
            worldState={null}
            sourceOverride={resource}
          />,
        )
      })
      const initialRow = {
        key: 'blue',
        value: { name: 'Ocean blue', hex: '#247ac5', likes: 0 },
      }
      await act(async () => {
        mock.streams[0]!.emit({
          status: 'current',
          seqno: 1n,
          value: [initialRow],
        })
      })
      expect(container.textContent).toContain('Ocean blue')
      expect(
        container.querySelector('[data-testid="refreshing"]')?.textContent,
      ).toBe('false')

      // Type a new search term; previous rows stay visible and catching-up shows.
      await act(async () => {
        setSearchExternal('coral')
      })
      expect(container.textContent).toContain('Ocean blue')
      expect(container.textContent).toContain('Catching up')
      expect(
        container.querySelector('[data-testid="refreshing"]')?.textContent,
      ).toBe('true')
      expect(mock.streams).toHaveLength(2)

      // Deliver the new query's rows; catching-up clears and new rows appear.
      const coralRow = {
        key: 'coral',
        value: { name: 'Coral', hex: '#d36b5e', likes: 2 },
      }
      await act(async () => {
        mock.streams[1]!.emit({
          status: 'current',
          seqno: 2n,
          value: [coralRow],
        })
      })
      expect(container.textContent).toContain('Coral')
      expect(container.textContent).not.toContain('Catching up')
      expect(
        container.querySelector('[data-testid="refreshing"]')?.textContent,
      ).toBe('false')
    } finally {
      await act(async () => root.unmount())
      container.remove()
    }
  })

  it('reports refused mutations in the frame with Try again and Dismiss, and honors notice: false', async () => {
    // Reject the first like mutation, then accept the retry with the same requestId.
    const mock = createControllableSource()
    mock.setMutateImpl(async () => {
      throw new SyncError('VALIDATION', 'Color was removed')
    })

    const View = defineView(colorsApp, function VoteView() {
      const rows = useQuery(colorsApp, 'ranked', { search: '' })
      const like = useMutation(colorsApp, 'like')
      const quietLike = useMutation(colorsApp, 'like', { notice: false })
      return (
        <Page title="Color votes">
          <div>{rows.length}</div>
          <Button onClick={() => void like({ id: 'blue' })}>Vote</Button>
          <Button onClick={() => void quietLike({ id: 'blue' })}>
            Quiet vote
          </Button>
          {quietLike.error ? (
            <div data-testid="own-error">{quietLike.error.message}</div>
          ) : null}
        </Page>
      )
    })

    const resource: Resource<AppSource<Schema>> = {
      value: mock.source,
      loading: false,
      error: null,
      retry: () => {},
    }
    const container = document.createElement('div')
    document.body.appendChild(container)
    const root = createRoot(container)
    try {
      await act(async () => {
        root.render(
          <View
            objectInfo={null}
            worldState={null}
            sourceOverride={resource}
          />,
        )
      })
      await act(async () => {
        mock.streams[0]!.emit({ status: 'current', seqno: 1n, value: [] })
      })

      // Trigger a refused vote and verify the frame notice shows message, Try again, and Dismiss.
      const voteBtn = [...container.querySelectorAll('button')].find(
        (b) => b.textContent === 'Vote',
      )!
      await act(async () => {
        voteBtn.click()
        await flushMicrotasks()
      })
      const notice = container.querySelector('[data-slot="mutation-notice"]')
      expect(notice?.textContent).toContain('Color was removed')
      expect(notice?.textContent).toContain('Try again')
      expect(notice?.textContent).toContain('Dismiss')
      const firstRequestId = mock.mutates[0]!.requestId

      // Try again sends the exact same requestId and clears the notice on success.
      mock.setMutateImpl(async () => 2)
      const tryAgainBtn = [...notice!.querySelectorAll('button')].find(
        (b) => b.textContent === 'Try again',
      )!
      await act(async () => {
        tryAgainBtn.click()
        await flushMicrotasks()
      })
      expect(mock.mutates).toHaveLength(2)
      expect(mock.mutates[1]!.requestId).toBe(firstRequestId)
      expect(
        container.querySelector('[data-slot="mutation-notice"]'),
      ).toBeNull()

      // Dismiss clears a refused notice without retrying.
      mock.setMutateImpl(async () => {
        throw new SyncError('VALIDATION', 'Rejected again')
      })
      await act(async () => {
        voteBtn.click()
        await flushMicrotasks()
      })
      const dismissBtn = [
        ...container
          .querySelector('[data-slot="mutation-notice"]')!
          .querySelectorAll('button'),
      ].find((b) => b.textContent === 'Dismiss')!
      await act(async () => {
        dismissBtn.click()
        await flushMicrotasks()
      })
      expect(
        container.querySelector('[data-slot="mutation-notice"]'),
      ).toBeNull()

      // With { notice: false }, the frame shows no notice and the view renders its own error.
      const quietBtn = [...container.querySelectorAll('button')].find(
        (b) => b.textContent === 'Quiet vote',
      )!
      await act(async () => {
        quietBtn.click()
        await flushMicrotasks()
      })
      expect(
        container.querySelector('[data-slot="mutation-notice"]'),
      ).toBeNull()
      expect(
        container.querySelector('[data-testid="own-error"]')?.textContent,
      ).toBe('Rejected again')
    } finally {
      await act(async () => root.unmount())
      container.remove()
    }
  })

  it('handles lost connection with Retry and renders distinct sentences for newer and missing builds', async () => {
    const mock = createControllableSource()
    const retry = vi.fn()
    const View = defineView(colorsApp, function SimpleView() {
      const rows = useQuery(colorsApp, 'ranked', { search: '' })
      return <div>{`rows:${rows.length}`}</div>
    })

    const container = document.createElement('div')
    document.body.appendChild(container)
    const root = createRoot(container)
    try {
      // 1. Live view loses connection -> shows failure with Retry, Retry recovers.
      const resource: Resource<AppSource<Schema>> = {
        value: mock.source,
        loading: false,
        error: null,
        retry,
      }
      await act(async () => {
        root.render(
          <View
            objectInfo={null}
            worldState={null}
            sourceOverride={resource}
          />,
        )
      })
      await act(async () => {
        mock.streams[0]!.emit({ status: 'current', seqno: 1n, value: [] })
      })
      expect(container.textContent).toContain('rows:0')

      await act(async () => {
        mock.streams[0]!.emit({
          status: 'error',
          error: new SyncError('UNAVAILABLE', 'Connection lost'),
        })
        await flushMicrotasks()
      })
      expect(container.textContent).toContain('Connection lost')
      const retryBtn = [...container.querySelectorAll('button')].find((b) =>
        b.textContent?.includes('Retry'),
      )!
      expect(retryBtn).toBeTruthy()
      await act(async () => {
        retryBtn.click()
      })
      expect(retry).toHaveBeenCalledTimes(1)

      // 2. Object newer than installed build -> shows dedicated sentence with no Retry button.
      await act(async () => {
        root.render(
          <View
            objectInfo={null}
            worldState={null}
            sourceOverride={{
              value: null,
              last: null,
              loading: false,
              error: new SyncError('SCHEMA_MISMATCH', 'Schema v2 > v1'),
              retry,
            }}
          />,
        )
      })
      expect(container.textContent).toContain('This object needs a newer build')
      expect(container.querySelectorAll('button')).toHaveLength(0)

      // 3. Missing build -> shows dedicated sentence with no Retry button.
      await act(async () => {
        root.render(
          <View
            objectInfo={null}
            worldState={null}
            sourceOverride={{
              value: null,
              last: null,
              loading: false,
              error: new SyncError('EXECUTABLE_MISSING', 'Not installed'),
              retry,
            }}
          />,
        )
      })
      expect(container.textContent).toContain(
        'The build for this object is missing',
      )
      expect(container.querySelectorAll('button')).toHaveLength(0)
    } finally {
      await act(async () => root.unmount())
      container.remove()
    }
  })

  it('applies build-chosen PluginStyleScope via withViewStyle without affecting outside elements', async () => {
    const mock = createControllableSource()
    const BaseView = defineView(colorsApp, function StyledView() {
      const rows = useQuery(colorsApp, 'ranked', { search: '' })
      return <div className="tracking-widest">{`styled:${rows.length}`}</div>
    })
    const StyledView = withViewStyle(BaseView, {
      scopeAttr: 'data-sw-app-colors',
      css: '@scope ([data-sw-app-colors]) { .tracking-widest { letter-spacing: 0.1em; } }',
    })

    const container = document.createElement('div')
    document.body.appendChild(container)
    const root = createRoot(container)
    try {
      await act(async () => {
        root.render(
          <div>
            <div data-testid="outside" className="tracking-widest">
              outside
            </div>
            <StyledView
              objectInfo={null}
              worldState={null}
              sourceOverride={{
                value: mock.source,
                loading: false,
                error: null,
                retry: () => {},
              }}
            />
          </div>,
        )
      })
      await act(async () => {
        mock.streams[0]!.emit({ status: 'current', seqno: 1n, value: [] })
        await flushMicrotasks()
      })
      const scopedRoot = container.querySelector('[data-sw-app-colors]')
      const outside = container.querySelector('[data-testid="outside"]')
      expect(scopedRoot).toBeTruthy()
      expect(outside?.hasAttribute('data-sw-app-colors')).toBe(false)
      expect(container.textContent).toContain('styled:0')
    } finally {
      await act(async () => root.unmount())
      container.remove()
    }
  })
})
