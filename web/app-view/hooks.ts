import {
  use,
  useCallback,
  useDeferredValue,
  useEffect,
  useLayoutEffect,
  useRef,
  useState,
} from 'react'

import type { App, Collections, Out, Row } from '../../sdk/app/index.js'
import { readAppDeclaration } from '../../sdk/app/index.js'
import { SyncError, publicError } from '../../sdk/sync/errors.js'
import { canonicalJSON, decodeJSON, encodeJSON } from '../../sdk/sync/json.js'
import { useAppViewContext } from './context.js'

type Names = Record<string, [unknown, unknown]>

/** RowOf names the record type of one collection without restating its schema. */
export type RowOf<A, K extends string> =
  A extends App<infer C, Names, Names>
    ? K extends keyof C
      ? Row<Out<C[K]>>
      : never
    : never

/** Mutate is one callable mutation with its observable pending, error, and retry controls. */
export interface Mutate<A, R> {
  (args: A): Promise<R>
  readonly pending: boolean
  readonly error: Error | undefined
  retry(): void
}

/** MutationOptions adjusts how one mutation reports failures. */
export interface MutationOptions {
  /** notice set to false suppresses the frame's failure notice so the view can render error itself. */
  notice?: boolean
}

// useLiveRead subscribes one hook slot to a ReadStore entry using deferred arguments.
function useLiveRead<R>(
  queryKeyPrefix: string,
  getDefinition: () => ReturnType<
    ReturnType<typeof readAppDeclaration>['getQueryDefinition']
  >,
  rawArgs: unknown,
): R {
  // Keep one stable slot symbol per mounted hook instance.
  const { readStore, setSlotRefreshing } = useAppViewContext()
  const [slot] = useState(() => Symbol(queryKeyPrefix))

  // Defer argument changes so committed rows stay visible while new rows load.
  const canonicalArgs = canonicalJSON(rawArgs === undefined ? null : rawArgs)
  const deferredArgs = useDeferredValue(canonicalArgs)
  const isStale = canonicalArgs !== deferredArgs
  const key = `${queryKeyPrefix}:${deferredArgs}`

  // Mirror the catching-up state into the frame after commit without forcing a sync flush.
  useEffect(() => {
    setSlotRefreshing(slot, isStale)
    return () => {
      setSlotRefreshing(slot, false)
    }
  }, [setSlotRefreshing, slot, isStale])

  // Start or read the watch stream during render so first load suspends cleanly.
  const definition = getDefinition()
  if (!definition) {
    throw new SyncError('VALIDATION', `Unknown query "${queryKeyPrefix}"`)
  }
  const parsedArgs: unknown = JSON.parse(deferredArgs)
  const snapshot = readStore.read(slot, key, definition, parsedArgs)

  // Commit the slot subscription synchronously in layout phase without using
  // useSyncExternalStore, so React 19 keeps deferred transitions off Suspense.
  const [, setRevision] = useState(0)
  useLayoutEffect(() => {
    return readStore.subscribe(slot, key, () => {
      setRevision((n) => n + 1)
    })
  }, [readStore, slot, key])

  // Suspend on first load, propagate errors to the frame boundary, or return rows.
  // The pending promise is the entry's stable first-load promise. use()
  // suspends until it resolves, and the entry stores its first snapshot before
  // resolving it, so a read after use() returns sees a settled snapshot.
  let settled = snapshot
  if (settled.status === 'pending') {
    use(settled.promise)
    settled = readStore.read(slot, key, definition, parsedArgs)
  }
  if (settled.status === 'pending') {
    throw new Error(`query "${queryKeyPrefix}" resolved without a snapshot`)
  }
  if (settled.status === 'error') {
    throw settled.error
  }
  return settled.value as R
}

/**
 * useQuery returns current rows for a declared query. First load suspends into
 * the frame, and argument changes keep previous rows visible until new rows arrive.
 */
export function useQuery<
  C extends Collections,
  M extends Names,
  Q extends Names,
  K extends keyof Q & string,
>(
  app: App<C, M, Q>,
  name: K,
  ...args: Q[K][0] extends void ? [] : [args: Q[K][0]]
): Q[K][1] {
  const declaration = readAppDeclaration(app)
  return useLiveRead<Q[K][1]>(
    `q:${name}`,
    () => declaration.getQueryDefinition(name),
    args[0],
  )
}

/** useRows returns the live rows of one declared collection without a separate query. */
export function useRows<
  C extends Collections,
  M extends Names,
  Q extends Names,
  K extends keyof C & string,
>(app: App<C, M, Q>, name: K, prefix?: string): Row<Out<C[K]>>[] {
  const declaration = readAppDeclaration(app)
  return useLiveRead<Row<Out<C[K]>>[]>(
    `r:${name}`,
    () => declaration.getRowsQueryDefinition(name),
    prefix !== undefined ? { prefix } : {},
  )
}

/** useMutation returns a callable mutation whose failures the frame reports by default. */
export function useMutation<
  C extends Collections,
  M extends Names,
  Q extends Names,
  K extends keyof M & string,
>(
  _app: App<C, M, Q>,
  name: K,
  options?: MutationOptions,
): Mutate<M[K][0], M[K][1]> {
  // Bind this mutation hook to the enclosing frame's notice sink.
  const { source, reportMutationNotice, clearMutationNotice } =
    useAppViewContext()
  const [noticeId] = useState(() => Symbol(`mutation:${name}`))
  const showNotice = options?.notice !== false

  // Track the single in-flight or last failed intent so retries reuse requestId.
  const [state, setState] = useState<{
    pending: boolean
    error: Error | undefined
  }>({ pending: false, error: undefined })
  const pendingRef = useRef(false)
  const lastIntentRef = useRef<{
    input: unknown
    requestId: string
  } | null>(null)
  const abortRef = useRef<AbortController | null>(null)

  // Abort any in-flight mutation and clear its frame notice when the view unmounts.
  useLayoutEffect(() => {
    return () => {
      abortRef.current?.abort()
      clearMutationNotice(noticeId)
    }
  }, [clearMutationNotice, noticeId])

  // Execute one mutation attempt with a fixed requestId and report refusal.
  const execute = useCallback(
    function runMutation(input: unknown, requestId: string): Promise<M[K][1]> {
      // Reject a concurrent call while an earlier intent is still pending.
      if (pendingRef.current) {
        const conflict = new SyncError(
          'CONFLICT',
          'An operation is still pending',
        )
        const rejected = Promise.reject(conflict)
        rejected.catch(() => {})
        return rejected
      }
      pendingRef.current = true
      setState({ pending: true, error: undefined })
      clearMutationNotice(noticeId)

      // Send the mutation through source.mutate and update hook and frame state.
      const controller = new AbortController()
      abortRef.current = controller
      const promise = source
        .mutate(name, input, { signal: controller.signal, requestId })
        .then(
          (result) => {
            pendingRef.current = false
            setState({ pending: false, error: undefined })
            clearMutationNotice(noticeId)
            return result as M[K][1]
          },
          (rawError: unknown) => {
            // Reset pending state and surface the error on the hook and optional frame notice.
            pendingRef.current = false
            if (controller.signal.aborted) {
              setState({ pending: false, error: undefined })
              return undefined as M[K][1]
            }
            const err = publicError(rawError)
            setState({ pending: false, error: err })
            if (showNotice) {
              reportMutationNotice({
                id: noticeId,
                message: err.message,
                retry: () => {
                  const intent = lastIntentRef.current
                  if (intent) void runMutation(intent.input, intent.requestId)
                },
              })
            }
            throw err
          },
        )

      // Mark the returned promise handled so fire-and-forget onClick handlers
      // never emit unhandledrejection while awaited callers still catch errors.
      promise.catch(() => {})
      return promise
    },
    [
      clearMutationNotice,
      name,
      noticeId,
      reportMutationNotice,
      showNotice,
      source,
    ],
  )

  // Callable entry point that snapshots input and mints a fresh requestId.
  const submit = useCallback(
    (args: M[K][0]): Promise<M[K][1]> => {
      const normalized =
        args === undefined ? null : decodeJSON(encodeJSON(args))
      const requestId = crypto.randomUUID()
      lastIntentRef.current = { input: normalized, requestId }
      return execute(normalized, requestId)
    },
    [execute],
  )

  // Retry re-submits the last failed intent with its original requestId.
  const retry = useCallback(() => {
    const intent = lastIntentRef.current
    if (!intent) return
    void execute(intent.input, intent.requestId)
  }, [execute])

  return Object.assign(submit, {
    pending: state.pending,
    error: state.error,
    retry,
  }) as Mutate<M[K][0], M[K][1]>
}

/** useRefreshing returns true while any query in this view is catching up to new arguments. */
export function useRefreshing(): boolean {
  return useAppViewContext().refreshing
}
