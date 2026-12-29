import toIt from './readablestream-to-it.js'
import { Source } from 'it-stream-types'
import { pipe } from 'it-pipe'
import { pushable } from 'it-pushable'
import { castToError, buildPushableSink } from 'starpc'

import {
  FetchRequestInfo,
  FetchResponse,
  ResponseInfo,
  FetchRequest,
} from './fetch.pb.js'
import { FetchService } from './fetch_srpc.pb.js'
import { Message } from '@aptre/protobuf-es-lite'

export interface ProxyFetchOpts {
  // abortSignal is an optional extra signal owned by the caller.
  abortSignal?: AbortSignal
  // headerTimeoutMs aborts the proxied fetch if the first response packet does
  // not arrive in time. When unset, no timeout is applied.
  headerTimeoutMs?: number
  // onComplete runs once when the proxied fetch finishes, errors, or is canceled,
  // including after a streaming response body ends.
  onComplete?: () => void
}

// createLinkedAbortController links a new controller to any provided parent
// signals and returns a cleanup callback for the listeners.
function createLinkedAbortController(
  ...signals: Array<AbortSignal | undefined>
) {
  const abortController = new AbortController()
  const cleanupFns: Array<() => void> = []
  const abort = (reason?: unknown) => {
    if (!abortController.signal.aborted) {
      abortController.abort(reason)
    }
  }

  for (const signal of signals) {
    if (!signal) {
      continue
    }
    if (signal.aborted) {
      abort(signal.reason)
      break
    }
    const onAbort = () => abort(signal.reason)
    signal.addEventListener('abort', onAbort, { once: true })
    cleanupFns.push(() => signal.removeEventListener('abort', onAbort))
  }

  return {
    abortController,
    cleanup: () => {
      for (const cleanupFn of cleanupFns) {
        cleanupFn()
      }
    },
  }
}

// waitForFirstPacket waits for the first response packet, optionally with a
// timeout tied into the provided abort controller.
async function waitForFirstPacket(
  it: AsyncIterator<Message<FetchResponse>>,
  abortController: AbortController,
  headerTimeoutMs?: number,
) {
  if (headerTimeoutMs == null) {
    return it.next()
  }

  return new Promise<IteratorResult<Message<FetchResponse>>>(
    (resolve, reject) => {
      const timer = globalThis.setTimeout(() => {
        abortController.abort(
          new Error(
            `timed out waiting ${headerTimeoutMs}ms for proxied fetch response headers`,
          ),
        )
      }, headerTimeoutMs)

      const onAbort = () => {
        clearTimeout(timer)
        const reason = abortController.signal.reason
        reject(
          reason instanceof Error
            ? reason
            : new Error('proxied fetch aborted before response headers'),
        )
      }

      abortController.signal.addEventListener('abort', onAbort, { once: true })
      it.next()
        .then((value) => {
          clearTimeout(timer)
          abortController.signal.removeEventListener('abort', onAbort)
          resolve(value)
        })
        .catch((err) => {
          clearTimeout(timer)
          abortController.signal.removeEventListener('abort', onAbort)
          reject(err)
        })
    },
  )
}

// nullBodyStatuses are the statuses whose Response must have a null body.
const nullBodyStatuses = new Set([101, 103, 204, 205, 304])

// buildFetchHeaders builds a Headers map from a Headers object.
export function buildFetchHeaders(headers: Headers): Record<string, string> {
  const result: Record<string, string> = {}
  headers.forEach((value: string, key: string) => {
    result[key] = value
  })
  return result
}

// buildFetchRequestInfo builds a FetchRequestInfo message from a Request.
export function buildFetchRequestInfo(
  request: Request,
  clientId: string,
  hasBody: boolean,
): FetchRequestInfo {
  return {
    method: request.method,
    url: request.url,
    headers: buildFetchHeaders(request.headers),
    clientId,
    destination: request.destination,
    integrity: request.integrity,
    mode: request.mode,
    redirect: request.redirect,
    referrer: request.referrer,
    referrerPolicy: request.referrerPolicy,
    hasBody,
  }
}

// buildRequestData builds a RequestData packet.
export function buildRequestData(
  data: Uint8Array | null,
  done: boolean,
): FetchRequest {
  return {
    body: {
      case: 'requestData',
      value: { data: data || new Uint8Array(0), done },
    },
  }
}

// toByteString coerces a DOMString into a ByteString-compatible string.
function toByteString(value: string): string {
  for (let i = 0; i < value.length; i += 1) {
    if (value.charCodeAt(i) > 0xff) {
      const bytes = new TextEncoder().encode(value)
      let result = ''
      for (const byte of bytes) {
        result += String.fromCharCode(byte)
      }
      return result
    }
  }
  return value
}

// buildResponseHeaders builds response headers that satisfy the DOM ByteString
// requirement enforced by the Response constructor.
export function buildResponseHeaders(
  headers: Record<string, string> | undefined,
): Headers | undefined {
  if (!headers) {
    return undefined
  }
  const result = new Headers()
  Object.entries(headers).forEach(([key, value]) => {
    result.append(key, toByteString(value))
  })
  return result
}

// buildResponseInit builds the ResponseInit from the ResponseInfo.
export function buildResponseInit(info: ResponseInfo): ResponseInit {
  return {
    headers: buildResponseHeaders(info.headers ?? undefined),
    status: info.status,
    statusText: info.statusText,
  }
}

// ResponseStreamLifecycle receives terminal callbacks for a streamed response body.
interface ResponseStreamLifecycle {
  onFinish?: () => void
  onCancel?: (reason?: unknown) => void
}

// buildResponseStream builds the ReadableStream for a response body.
export function buildResponseStream(
  it: AsyncIterator<Message<FetchResponse>>,
  lifecycle?: ResponseStreamLifecycle,
): ReadableStream {
  let settled = false
  const finish = () => {
    if (settled) return
    settled = true
    lifecycle?.onFinish?.()
  }
  const cancel = (reason?: unknown) => {
    if (settled) return
    settled = true
    lifecycle?.onCancel?.(reason)
  }

  async function readResponse(
    controller: ReadableStreamDefaultController<Uint8Array>,
  ) {
    while (it) {
      const next = await it.next()
      if (next.done) {
        // The server always sends a final ResponseData packet with done=true
        // after the last body bytes. Iterator EOF before that packet means the
        // transport or remote ended early: the body is incomplete and must
        // error instead of closing as a clean (truncated) response.
        const err = new Error(
          'fetch response stream ended before the final done packet',
        )
        cancel(err)
        controller.error(err)
        return
      }
      const value = next.value
      if (value?.body?.case !== 'responseData') {
        continue
      }
      const responseDataPkt = value.body.value
      const responseData = responseDataPkt?.data
      if (responseData && responseData.length) {
        controller.enqueue(responseData)
      }
      if (responseDataPkt?.done) {
        finish()
        void Promise.resolve(it.return?.()).catch(() => undefined)
        controller.close()
        return
      }
    }
  }
  // bodyInit is the streaming response body.
  return new ReadableStream<Uint8Array>({
    start(controller) {
      readResponse(controller).catch((err) => {
        const error = castToError(err, 'fetch response data')
        cancel(error)
        controller.error(error)
      })
    },
    cancel(reason) {
      cancel(reason)
      if (it.return) {
        void Promise.resolve(it.return(reason)).catch(() => undefined)
      }
    },
  })
}

// transformRequestData wraps a Uint8Array source in RequestData packets.
// Transform<Uint8Array, FetchRequest>
export async function* transformRequestData(
  source: Source<Uint8Array>,
): AsyncIterable<FetchRequest> {
  for await (const pkt of source) {
    if (Array.isArray(pkt)) {
      for (const p of pkt) {
        yield* [buildRequestData(p, false)]
      }
    } else {
      yield* [buildRequestData(pkt, false)]
    }
  }
  yield buildRequestData(null, true)
}

// proxyFetch proxies a Fetch request to a remote Fetch service.
export async function proxyFetch(
  svc: FetchService,
  request: Request,
  clientId: string,
  opts?: ProxyFetchOpts,
): Promise<Response> {
  let resultIt: AsyncIterator<Message<FetchResponse>> | null = null
  const { abortController, cleanup } = createLinkedAbortController(
    request.signal,
    opts?.abortSignal,
  )
  let released = false
  const releaseFetch = () => {
    if (released) return
    released = true
    cleanup()
    opts?.onComplete?.()
  }
  const fetchRequestStream = pushable<FetchRequest>({
    objectMode: true,
  })
  let handedOffToBody = false
  try {
    // Build the request metadata and enqueue the opening info packet.
    const requestBody = request.body
    const hasBody = !!requestBody
    const fetchRequestInfo = buildFetchRequestInfo(request, clientId, hasBody)
    fetchRequestStream.push({
      body: {
        case: 'requestInfo',
        value: fetchRequestInfo,
      },
    })

    // TODO: Browsers do not cancel request.signal when the request is canceled.
    // This cancellation failure is a long-standing browser bug and is not yet
    // fixed.
    // See: https://github.com/w3c/ServiceWorker/issues/1544
    const resultIterable = svc.Fetch(fetchRequestStream, abortController.signal)

    // Stream the request body, or end the request stream immediately for bodyless requests.
    if (hasBody) {
      const bodyIt = toIt(requestBody)
      const fetchRequestSink =
        buildPushableSink<FetchRequest>(fetchRequestStream)
      pipe(bodyIt, transformRequestData, fetchRequestSink)
        .catch((err) => fetchRequestStream.end(err))
        .then(() => fetchRequestStream.end())
    } else {
      fetchRequestStream.end()
    }

    // wait for the first packet w/ the response headers
    resultIt = resultIterable[Symbol.asyncIterator]()

    // firstPkt contains the result headers.
    const firstPkt = await waitForFirstPacket(
      resultIt,
      abortController,
      opts?.headerTimeoutMs,
    )
    const firstPktResp: FetchResponse = firstPkt?.value
    const firstPktBody = firstPktResp?.body
    if (!firstPktBody || !firstPkt || firstPkt.done) {
      throw new Error('empty fetch rpc response')
    }
    if (firstPktBody.case !== 'responseInfo') {
      throw new Error('expected response info as first packet')
    }

    // responseInit is the headers and other immediate information.
    const responseInfo = firstPktBody.value
    const responseInit = buildResponseInit(responseInfo)

    // A null body status such as 304 Not Modified cannot carry a body.
    if (nullBodyStatuses.has(responseInfo.status ?? 0)) {
      fetchRequestStream.end()
      void Promise.resolve(resultIt.return?.()).catch(() => undefined)
      abortController.abort()
      return new Response(null, responseInit)
    }

    // Transfer stream and abort ownership to the response body until it finishes or cancels.
    handedOffToBody = true
    return new Response(
      buildResponseStream(resultIt, {
        onFinish: () => {
          fetchRequestStream.end()
          releaseFetch()
        },
        onCancel: (reason) => {
          fetchRequestStream.end()
          if (!abortController.signal.aborted) {
            abortController.abort(reason)
          }
          releaseFetch()
        },
      }),
      responseInit,
    )
  } catch (err) {
    fetchRequestStream.end()
    if (!abortController.signal.aborted) {
      abortController.abort(err)
    }
    if (resultIt?.return) {
      void Promise.resolve(resultIt.return(err)).catch(() => undefined)
    }
    const error = castToError(err, 'failed to start fetch request')
    logProxyFetchError(error)

    const { status: responseStatus, message: responseMessage } =
      classifyProxyFetchError(error)

    const responseBlob = new Blob([responseMessage + '\n'], {
      type: 'text/plain',
    })
    return new Response(responseBlob, {
      headers: { 'Content-Type': 'text/plain' },
      status: responseStatus,
      // statusText: 'Error: ' + error.message,
    })
  } finally {
    if (!handedOffToBody) {
      releaseFetch()
    }
  }
}

// classifyProxyFetchError maps a proxied-fetch failure to a synthesized
// response status and message. A network or CORS failure (the fetch never
// reached the origin) is reported as 503 with a reachability message, distinct
// from an internal proxy error (500) that carries the underlying message.
// This distinction keeps a transport failure from masquerading as an origin
// HTTP status.
export function classifyProxyFetchError(error: Error): {
  status: number
  message: string
} {
  if (isNetworkFetchError(error)) {
    return {
      status: 503,
      message: 'Could not reach the service (network or CORS error).',
    }
  }
  return { status: 500, message: error.message }
}

// isNetworkFetchError reports whether an error is a browser network or CORS
// failure rather than a real HTTP response or an internal proxy error.
function isNetworkFetchError(error: Error): boolean {
  return /failed to fetch|networkerror|load failed|err_network|err_connection|cors/i.test(
    error.message,
  )
}

function logProxyFetchError(error: Error) {
  try {
    console.error('fetch: proxyFetch catch error', error)
  } catch (err) {
    if (!isBrokenPipeError(err)) {
      throw err
    }
  }
}

function isBrokenPipeError(err: unknown): boolean {
  return (
    typeof err === 'object' &&
    err !== null &&
    'code' in err &&
    err.code === 'EPIPE'
  )
}
