import {
  DependencyList,
  RefObject,
  useEffect,
  useInsertionEffect,
  useMemo,
  useRef,
  useState,
} from 'react'
import { Client } from 'starpc'
import { useBldrContext } from './bldr-context.js'

import {
  WebDocument as BldrWebDocument,
  WebView as BldrWebView,
  RetryOpts,
  retryWithAbort,
  compareUint8Arrays,
} from '@aptre/bldr'

/** Destructor is the destructor type from React. */
export type Destructor = () => void

/**
 * WebViewHostClientEffect is the callback function type for
 * useWebViewHostClient.
 * @param client - The RPC client instance
 * @param abortSignal - Signal for aborting operations
 * @param webDocument - The web document instance
 * @param webView - The web view instance
 * @returns Optional destructor function.
 */
export type WebViewHostClientEffect = (
  client: Client,
  abortSignal: AbortSignal,
  webDocument: BldrWebDocument,
  webView: BldrWebView,
) => void | Destructor

/**
 * useWebViewHostClient builds a client and abort signal for the web view host.
 * @param effect - The effect callback to run with the client
 * @param deps - Optional dependencies that trigger effect re-runs.
 */
export function useWebViewHostClient(
  effect: WebViewHostClientEffect,
  deps?: DependencyList,
) {
  const bldrContext = useBldrContext()
  const webDocument = bldrContext?.webDocument
  const webView = bldrContext?.webView
  useEffect(
    () => {
      if (!webDocument || !webView) {
        return
      }
      const client = webDocument.buildWebViewHostClient(webView.getUuid())
      const cancel = new AbortController()
      const destructor = effect(client, cancel.signal, webDocument, webView)
      return () => {
        cancel.abort()
        if (destructor) {
          destructor()
        }
      }
    },
    [webDocument, webView, ...(deps ?? [])], // eslint-disable-line
  )
}

/**
 * WebViewHostServiceClientEffect is the callback function type for
 * useWebViewHostServiceClient.
 * @template T - The service client implementation type
 * @param impl - The service client implementation
 * @param abortSignal - Signal for aborting operations
 * @param webDocument - The web document instance
 * @param webView - The web view instance
 * @param client - The base RPC client instance
 * @returns Optional destructor function.
 */
export type WebViewHostServiceClientEffect<T> = (
  impl: T,
  abortSignal: AbortSignal,
  webDocument: BldrWebDocument,
  webView: BldrWebView,
  client: Client,
) => void | Destructor

/**
 * useWebViewHostServiceClient builds a client implementation and abort signal
 * for the web view host.
 * @template T - The service client implementation type
 * @param ctor - Constructor function that creates the service client
 * @param effect - The effect callback to run with the client
 * @param deps - Optional dependencies that trigger effect re-runs.
 */
export function useWebViewHostServiceClient<T>(
  ctor: (c: Client) => T,
  effect: WebViewHostServiceClientEffect<T>,
  deps?: DependencyList,
) {
  useWebViewHostClient((client, abortSignal, webDocument, webView) => {
    return effect(ctor(client), abortSignal, webDocument, webView, client)
  }, deps)
}

/**
 * useAbortSignal returns an AbortSignal which is canceled when the deps change.
 * @param deps - Optional dependencies that trigger signal abortion when changed
 * @returns An AbortSignal that is canceled on dependency changes.
 */
export function useAbortSignal(deps: DependencyList = []): AbortSignal {
  const abortController = useMemo(
    () => new AbortController(),
    [...deps], // eslint-disable-line
  )
  useEffect(() => {
    return () => abortController.abort()
  }, [abortController])
  return abortController.signal
}

/**
 * useAbortSignalEffect wraps an effect with an abort signal.
 * @param effect - The effect callback that receives an abort signal
 * @param deps - Optional dependencies that trigger effect re-runs.
 */
export function useAbortSignalEffect(
  effect: (signal: AbortSignal) => void | (() => void),
  deps?: DependencyList,
) {
  useEffect(
    () => {
      const controller = new AbortController()
      const signal = controller.signal
      const teardown = effect(signal)

      return () => {
        controller.abort()
        if (teardown) {
          teardown()
        }
      }
    },
    [...(deps ?? [])], // eslint-disable-line
  )
}

/**
 * useRetryWithAbort calls the function with an abort signal and retries on
 * error.
 * The signal is aborted when the component is unmounted or deps change.
 *
 * @param cb - The async callback function to retry
 * @param opts - Optional retry configuration options
 * @param deps - Optional dependencies that trigger retries when changed.
 */
export function useRetryWithAbort(
  cb: (abortSignal: AbortSignal) => Promise<void>,
  opts?: RetryOpts,
  deps?: DependencyList,
) {
  useAbortSignalEffect((signal) => {
    retryWithAbort(signal, cb, opts)
  }, deps)
}

/**
 * useLatestRef returns a ref holding the most recently rendered value.
 *
 * The ref updates before layout effects run, so effects and event handlers
 * always read the value from the latest commit. changed runs in a passive
 * effect after value differs from the value last reported.
 *
 * @param value - The value to track
 * @param changed - Optional callback called when the value changes from
 * initial value
 * @returns A ref object containing the latest value.
 */
export function useLatestRef<T>(
  value: T,
  changed?: (value: T) => void,
): RefObject<T> {
  const ref = useRef(value)
  const changedRef = useRef(changed)
  const reportedRef = useRef(value)

  // Publish the committed value and callback before any effect reads them.
  useInsertionEffect(() => {
    ref.current = value
    changedRef.current = changed
  })

  // Report each distinct committed value once.
  useEffect(() => {
    if (reportedRef.current === value) {
      return
    }
    reportedRef.current = value
    changedRef.current?.(value)
  }, [value])

  return ref
}

/**
 * useMemoUint8Array memoizes a Uint8Array to prevent unnecessary re-renders.
 *
 * @param value - The Uint8Array to memoize
 * @returns The memoized Uint8Array.
 */
export function useMemoUint8Array(value: Uint8Array | null): Uint8Array | null {
  return useMemoEqual(value, compareUint8Arrays)
}

/**
 * useMemoEqual memoizes a value using custom equality comparison.
 * The hook returns the memoized value if the new value is considered equal.
 *
 * @template T - The value type
 * @param value - The value to potentially memoize
 * @param checkEqual - Optional function to compare values for equality
 * @returns The memoized value if equal, otherwise the new value.
 */
export function useMemoEqual<T>(
  value: T,
  checkEqual?: (v1: NonNullable<T>, v2: NonNullable<T>) => boolean,
): T {
  const ref = useRef<T>(value)

  const isEqual =
    value === ref.current ||
    (value != null &&
      ref.current != null &&
      checkEqual &&
      checkEqual(value, ref.current))

  if (!isEqual) {
    ref.current = value
  }

  return ref.current
}

// setIfChanged generates a setter which checks if the two values are equal and preserves the old value if not.
export function setIfChanged<S>(
  next: S,
  checkEqual?: (v1: NonNullable<S>, v2: NonNullable<S>) => boolean,
): (prevState: S | null) => S {
  return (prev: S | null): S => {
    if (prev == null || next == null) return next
    return prev === next || (checkEqual && checkEqual(prev, next)) ? prev : next
  }
}

/**
 * useWatchStateRpc uses a RPC function to watch for state changes and return
 * updated values.
 *
 * The hook returns the latest message from the RPC call. The hook returns null
 * if the RPC function or request message is null. The hook restarts the RPC if
 * the function or request changes.
 *
 * @template T - The response type
 * @template R - The request type
 * @param watchStateRpc - RPC function that returns state updates
 * @param req - The request message to send
 * @param checkReqEqual - Function to compare request objects
 * @param checkRespEqual - Optional function to compare response objects
 * @param retryOpts - Optional retry configuration
 * @param deps - Optional dependencies that trigger RPC restart
 * @returns The latest state value or null.
 */
export function useWatchStateRpc<T, R = unknown>(
  watchStateRpc:
    | ((req: R, abortSignal: AbortSignal) => AsyncIterable<T>)
    | ((req: R, abortSignal: AbortSignal) => AsyncIterable<T> | null)
    | null
    | undefined,
  req: R | null | undefined,
  checkReqEqual: (v1: R, v2: R) => boolean,
  checkRespEqual?: (v1: T, v2: T) => boolean,
  retryOpts?: RetryOpts,
  deps?: DependencyList,
): T | null {
  // A snapshot belongs to the exact stream and request that produced it.
  const memoizedReq = useMemoEqual(req, checkReqEqual)
  // Caller deps extend the stream identity, so the list cannot be a literal.
  const generation = useMemo(
    () => ({}),
    // oxlint-disable-next-line react/use-memo, react/exhaustive-deps
    [watchStateRpc, memoizedReq, ...(deps ?? [])],
  )
  const [snapshot, setSnapshot] = useState<{
    generation: object
    value: T | null
  } | null>(null)

  // Replacement cancels the old producer, so a late emission cannot publish
  // state.
  useRetryWithAbort(
    async (signal) => {
      if (signal.aborted) return
      const stream =
        watchStateRpc != null && memoizedReq != null
          ? watchStateRpc(memoizedReq, signal)
          : null
      if (!stream) {
        setSnapshot({ generation, value: null })
        return
      }
      for await (const value of stream) {
        if (signal.aborted) return
        setSnapshot((previous) => {
          if (
            previous?.generation === generation &&
            previous.value != null &&
            (value === previous.value ||
              checkRespEqual?.(value, previous.value))
          ) {
            return previous
          }
          return { generation, value }
        })
      }
    },
    retryOpts,
    [generation],
  )

  // Hide the previous owner's value immediately, before effect cleanup runs.
  return snapshot?.generation === generation ? snapshot.value : null
}

/**
 * useGetValueRpc uses a RPC function to get a value via RPC when the request
 * changes.
 * The hook is similar to useWatchStateRpc but uses one-time RPC calls that
 * return a single value.
 *
 * @template T - The response value type
 * @template R - The request type
 * @param getValueRpc - RPC function to call to get the value
 * @param req - The request value to send
 * @param checkReqEqual - Function to compare request values
 * @param checkRespEqual - Optional function to compare response values
 * @param retryOpts - Optional retry configuration
 * @param deps - Optional dependencies that trigger RPC restart
 * @returns The value returned by the RPC call, or null if unavailable.
 */
export function useGetValueRpc<T, R = unknown>(
  getValueRpc:
    | ((req: R, abortSignal: AbortSignal) => Promise<T>)
    | null
    | undefined,
  req: R | null | undefined,
  checkReqEqual: (v1: R, v2: R) => boolean,
  checkRespEqual?: (v1: T, v2: T) => boolean,
  retryOpts?: RetryOpts,
  deps?: DependencyList,
): T | null {
  const [currValue, setCurrValue] = useState<T | null>(null)
  const memoizedReq = useMemoEqual(req, checkReqEqual)

  useRetryWithAbort(
    async (signal) => {
      if (getValueRpc == null || memoizedReq == null || signal.aborted) {
        setCurrValue(null)
        return
      }

      const resp = await getValueRpc(memoizedReq, signal)
      // A superseded call must not overwrite a newer response.
      if (signal.aborted) return
      setCurrValue(setIfChanged<T | null>(resp, checkRespEqual))
    },
    retryOpts,
    [getValueRpc, memoizedReq, ...(deps ?? [])],
  )

  return currValue == null || getValueRpc == null || memoizedReq == null
    ? null
    : currValue
}

/**
 * useSetValueRpc uses a RPC function to set a value via RPC when the value
 * changes.
 * The hook returns a boolean indicating if the state was successfully set.
 * The RPC is expected to return immediately.
 *
 * @template T - The value type to set
 * @template R - The RPC response type
 * @param setValueRpc - RPC function to call when setting the value
 * @param req - The request value to send
 * @param checkReqEqual - Optional function to compare request values
 * @param retryOpts - Optional retry configuration
 * @param deps - Optional dependencies that trigger RPC restart
 * @returns Boolean indicating if the state was successfully set.
 */
export function useSetValueRpc<T, R = unknown>(
  setValueRpc:
    | ((req: T, abortSignal: AbortSignal) => Promise<R>)
    | null
    | undefined,
  req: T | null | undefined,
  checkReqEqual?: (v1: NonNullable<T>, v2: NonNullable<T>) => boolean,
  retryOpts?: RetryOpts,
  deps?: DependencyList,
): boolean {
  const currValue = useMemoEqual<T | null | undefined>(req, checkReqEqual)
  const [wasSet, setWasSet] = useState(false)

  useRetryWithAbort(
    async (signal) => {
      if (!setValueRpc || currValue == null) {
        setWasSet(false)
        return
      }
      await setValueRpc(currValue, signal)
      setWasSet(true)
    },
    retryOpts,
    [setValueRpc, currValue, ...(deps ?? [])],
  )

  return wasSet
}

/**
 * useDocumentVisibility tracks the document's visibility state.
 *
 * The hook returns the current visibility state of the document. The state can
 * be:
 * - 'visible': the page content may be at least partially visible
 * - 'hidden': the page content is not visible (minimized or in background)
 * - 'prerender': the page content is being prerendered and not visible
 *
 * The hook automatically updates when the visibility state changes.
 *
 * @returns The current {@link DocumentVisibilityState} of the document.
 */
export function useDocumentVisibility(): DocumentVisibilityState {
  // The first browser render must match the SSR fallback. Visibility changes
  // after hydration publish the live browser state without caller guards.
  const [documentVisibility, setDocumentVisibility] =
    useState<DocumentVisibilityState>('visible')

  useEffect(() => {
    if (typeof document === 'undefined') return

    const update = () => setDocumentVisibility(document.visibilityState)
    document.addEventListener('visibilitychange', update)
    return () => document.removeEventListener('visibilitychange', update)
  }, [])

  return documentVisibility
}
