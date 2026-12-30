import { describe, expect, it, vi } from 'vitest'

import type { FetchRequest } from './fetch.pb.js'
import type { FetchService } from './fetch_srpc.pb.js'
import {
  classifyProxyFetchError,
  proxyFetch,
  transformRequestData,
} from './fetch.js'

describe('classifyProxyFetchError', () => {
  it('reports network and CORS failures as 503, not an origin status', () => {
    for (const message of [
      'Failed to fetch',
      'NetworkError when attempting to fetch resource',
      'Load failed',
      'request blocked by CORS policy',
    ]) {
      const result = classifyProxyFetchError(new Error(message))
      expect(result.status).toBe(503)
      expect(result.message).toMatch(/network or CORS/i)
    }
  })

  it('reports internal proxy failures as 500 carrying the message', () => {
    const result = classifyProxyFetchError(new Error('socket closed'))
    expect(result.status).toBe(500)
    expect(result.message).toBe('socket closed')
  })
})

describe('proxyFetch', () => {
  it('synthesizes a 503 response for a network/CORS fetch failure', async () => {
    const svc: FetchService = {
      Fetch() {
        throw new Error('Failed to fetch')
      },
    }

    const resp = await proxyFetch(
      svc,
      new Request('https://example.test/api/pair'),
      'client-1',
    )

    expect(resp.status).toBe(503)
    await expect(resp.text()).resolves.toMatch(/network or CORS/i)
  })

  it('returns a 500 response when response headers never arrive before timeout', async () => {
    vi.useFakeTimers()
    try {
      const svc: FetchService = {
        Fetch() {
          return {
            [Symbol.asyncIterator]() {
              return {
                next: () => new Promise(() => {}),
              }
            },
          }
        },
      }

      const respPromise = proxyFetch(
        svc,
        new Request('https://example.test/p/test'),
        'client-1',
        { headerTimeoutMs: 50 },
      )

      await vi.advanceTimersByTimeAsync(50)
      const resp = await respPromise

      expect(resp.status).toBe(500)
      await expect(resp.text()).resolves.toContain(
        'timed out waiting 50ms for proxied fetch response headers',
      )
    } finally {
      vi.useRealTimers()
    }
  })

  it('returns a 304 response with a null body and closes the stream', async () => {
    // The service answers with response info for a 304 and nothing else.
    const closed = vi.fn()
    const svc: FetchService = {
      Fetch() {
        return {
          [Symbol.asyncIterator]() {
            return {
              next: () =>
                Promise.resolve({
                  done: false,
                  value: {
                    body: {
                      case: 'responseInfo',
                      value: { status: 304, headers: { etag: '"a"' } },
                    },
                  },
                }),
              return: () => {
                closed()
                return Promise.resolve({ done: true, value: undefined })
              },
            }
          },
        }
      },
    }

    // Proxy a conditional module request.
    const resp = await proxyFetch(
      svc,
      new Request('https://example.test/b/fe/s/a.ts'),
      'client-1',
    )

    // The response has no body and the stream is closed.
    expect(resp.status).toBe(304)
    expect(resp.body).toBeNull()
    expect(resp.headers.get('etag')).toBe('"a"')
    expect(closed).toHaveBeenCalled()
  })

  it('aborts the proxied fetch when the caller-owned signal aborts', async () => {
    const outerAbort = new AbortController()
    let observedSignal: AbortSignal | undefined

    const svc: FetchService = {
      Fetch(_request, signal) {
        observedSignal = signal
        return {
          [Symbol.asyncIterator]() {
            return {
              next: () =>
                new Promise<IteratorResult<never>>((_, reject) => {
                  signal?.addEventListener(
                    'abort',
                    () => reject(new Error('aborted by owner')),
                    { once: true },
                  )
                }),
            }
          },
        }
      },
    }

    const respPromise = proxyFetch(
      svc,
      new Request('https://example.test/p/test'),
      'client-1',
      { abortSignal: outerAbort.signal },
    )
    outerAbort.abort(new Error('client closed'))

    const resp = await respPromise
    expect(observedSignal?.aborted).toBe(true)
    expect(resp.status).toBe(500)
    await expect(resp.text()).resolves.toContain('aborted by owner')
  })

  it('still returns an error response when proxy error logging hits EPIPE', async () => {
    const logErr = new Error('write EPIPE') as Error & { code: string }
    logErr.code = 'EPIPE'
    const errorSpy = vi.spyOn(console, 'error').mockImplementation(() => {
      throw logErr
    })
    try {
      const svc: FetchService = {
        Fetch() {
          throw new Error('socket closed')
        },
      }

      const resp = await proxyFetch(
        svc,
        new Request('https://example.test/p/test'),
        'client-1',
      )

      expect(resp.status).toBe(500)
      await expect(resp.text()).resolves.toContain('socket closed')
    } finally {
      errorSpy.mockRestore()
    }
  })

  it('errors the response body when the stream ends before the done packet', async () => {
    const svc: FetchService = {
      Fetch() {
        return (async function* () {
          yield {
            body: {
              case: 'responseInfo',
              value: {
                status: 200,
                statusText: 'OK',
                headers: { 'content-type': 'text/javascript' },
              },
            },
          }
          yield {
            body: {
              case: 'responseData',
              value: {
                data: new TextEncoder().encode('partial module body'),
                done: false,
              },
            },
          }
          // iterator ends without a final done packet: truncated body
        })()
      },
    }

    const resp = await proxyFetch(
      svc,
      new Request('https://example.test/b/pa/app/module.mjs'),
      'client-1',
    )

    expect(resp.status).toBe(200)
    await expect(resp.text()).rejects.toThrow(
      'fetch response stream ended before the final done packet',
    )
  })

  it('reads a complete Sonner-sized module response through the proxy stream', async () => {
    const moduleTail = 'export const toast = "sonner";\n'
      .repeat(3)
      .padEnd(105, '/')
    const body = `${'x'.repeat(32 * 1024)}${moduleTail}`
    expect(new TextEncoder().encode(body)).toHaveLength(32873)
    const svc: FetchService = {
      Fetch() {
        return (async function* () {
          yield {
            body: {
              case: 'responseInfo',
              value: {
                status: 200,
                statusText: 'OK',
                headers: {
                  'content-length': String(body.length),
                  'content-type': 'text/javascript; charset=utf-8',
                },
              },
            },
          }
          yield {
            body: {
              case: 'responseData',
              value: {
                data: new TextEncoder().encode(body.slice(0, 32 * 1024)),
                done: false,
              },
            },
          }
          yield {
            body: {
              case: 'responseData',
              value: {
                data: new TextEncoder().encode(body.slice(32 * 1024)),
                done: false,
              },
            },
          }
          yield {
            body: {
              case: 'responseData',
              value: {
                data: new Uint8Array(),
                done: true,
              },
            },
          }
        })()
      },
    }

    const resp = await proxyFetch(
      svc,
      new Request('https://example.test/b/pkg/sonner/dist/index.mjs'),
      'client-1',
    )

    expect(resp.status).toBe(200)
    expect(resp.headers.get('content-length')).toBe(String(body.length))
    await expect(resp.text()).resolves.toBe(body)
  })

  it('errors a Sonner-sized module response when the transport closes after headers and body bytes', async () => {
    const moduleTail = 'export const toast = "sonner";\n'
      .repeat(3)
      .padEnd(105, '/')
    const body = `${'x'.repeat(32 * 1024)}${moduleTail}`
    expect(new TextEncoder().encode(body)).toHaveLength(32873)
    const svc: FetchService = {
      Fetch() {
        return (async function* () {
          yield {
            body: {
              case: 'responseInfo',
              value: {
                status: 200,
                statusText: 'OK',
                headers: {
                  'content-length': String(body.length),
                  'content-type': 'text/javascript; charset=utf-8',
                },
              },
            },
          }
          yield {
            body: {
              case: 'responseData',
              value: {
                data: new TextEncoder().encode(body.slice(0, 32 * 1024)),
                done: false,
              },
            },
          }
          yield {
            body: {
              case: 'responseData',
              value: {
                data: new TextEncoder().encode(body.slice(32 * 1024)),
                done: false,
              },
            },
          }
        })()
      },
    }

    const resp = await proxyFetch(
      svc,
      new Request('https://example.test/b/pkg/sonner/dist/index.mjs'),
      'client-1',
    )

    expect(resp.status).toBe(200)
    await expect(resp.text()).rejects.toThrow(
      'fetch response stream ended before the final done packet',
    )
  })

  it('returns the proxied response when a header value contains unicode', async () => {
    const svc: FetchService = {
      Fetch() {
        return (async function* () {
          yield {
            body: {
              case: 'responseInfo',
              value: {
                status: 200,
                statusText: 'OK',
                headers: {
                  'content-disposition':
                    'attachment; filename="Screenshot\u202f2026.png"',
                },
              },
            },
          }
          yield {
            body: {
              case: 'responseData',
              value: {
                data: new TextEncoder().encode('ok'),
                done: true,
              },
            },
          }
        })()
      },
    }

    const resp = await proxyFetch(
      svc,
      new Request('https://example.test/p/test'),
      'client-1',
    )

    expect(resp.status).toBe(200)
    expect(resp.headers.get('content-disposition')).toBeTruthy()
    await expect(resp.text()).resolves.toBe('ok')
  })

  it('ends fetchRequestStream immediately for bodyless GET requests and tracks onComplete through body cancel', async () => {
    // Capture the request stream EOF and abort signal observed by FetchService.
    let requestStreamEnded = false
    let fetchAborted = false
    const onComplete = vi.fn()
    const svc: FetchService = {
      Fetch(requestStream, abortSignal) {
        void (async () => {
          for await (const _ of requestStream) {
            // drain
          }
          requestStreamEnded = true
        })()
        abortSignal?.addEventListener(
          'abort',
          () => {
            fetchAborted = true
          },
          { once: true },
        )
        return (async function* () {
          yield {
            body: {
              case: 'responseInfo',
              value: { status: 200, statusText: 'OK' },
            },
          }
          yield {
            body: {
              case: 'responseData',
              value: { data: new Uint8Array([1, 2, 3]), done: false },
            },
          }
          await new Promise<void>((resolve) => {
            abortSignal?.addEventListener('abort', () => resolve(), {
              once: true,
            })
          })
        })()
      },
    }

    // Headers arrive while the body is still streaming, so onComplete has not fired yet.
    const resp = await proxyFetch(
      svc,
      new Request('https://example.test/b/pa/app.js'),
      'client-1',
      { onComplete },
    )
    await Promise.resolve()
    expect(requestStreamEnded).toBe(true)
    expect(onComplete).not.toHaveBeenCalled()

    // Canceling the streaming response body aborts the Fetch RPC and runs onComplete once.
    await resp.body?.cancel('navigated away')
    expect(fetchAborted).toBe(true)
    expect(onComplete).toHaveBeenCalledOnce()
  })
})

describe('transformRequestData', () => {
  it('emits a final done packet after streaming all body chunks', async () => {
    const chunks = [
      new TextEncoder().encode('hello '),
      new TextEncoder().encode('world'),
    ]
    const packets = []
    for await (const pkt of transformRequestData(
      (async function* () {
        for (const chunk of chunks) {
          yield chunk
        }
      })(),
    )) {
      packets.push(pkt)
    }

    expect(packets).toHaveLength(3)
    expect(packets[0]?.body).toEqual({
      case: 'requestData',
      value: { data: chunks[0], done: false },
    })
    expect(packets[1]?.body).toEqual({
      case: 'requestData',
      value: { data: chunks[1], done: false },
    })
    expect(packets[2]?.body).toEqual({
      case: 'requestData',
      value: { data: new Uint8Array(0), done: true },
    })
  })

  it('does not emit a done packet if the request body stream throws', async () => {
    const packets: FetchRequest[] = []
    await expect(
      (async () => {
        for await (const pkt of transformRequestData(
          (async function* () {
            yield new TextEncoder().encode('partial')
            throw new Error('body aborted')
          })(),
        )) {
          packets.push(pkt)
        }
      })(),
    ).rejects.toThrow('body aborted')

    expect(packets).toHaveLength(1)
    expect(packets[0]?.body?.case).toBe('requestData')
    if (packets[0]?.body?.case === 'requestData') {
      expect(packets[0].body.value.done).toBe(false)
    }
  })
})
