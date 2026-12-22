import { afterEach, describe, expect, it, vi } from 'vitest'

import { openBoundSocketStream } from './bound-socket.js'

// RefusedSocket is a websocket whose dial always fails, as a browser reports
// both a refused upgrade and an unreachable listener.
class RefusedSocket extends EventTarget {
  binaryType = 'blob'

  constructor() {
    super()
    queueMicrotask(() => this.dispatchEvent(new Event('error')))
  }
}

describe('openBoundSocketStream', () => {
  afterEach(() => vi.unstubAllGlobals())

  it.each([
    ['the listener refuses the capability', () => ({ status: 401 }), 1],
    ['the listener accepts the capability', () => ({ status: 426 }), 0],
    [
      'the listener is unreachable',
      () => {
        throw new TypeError('Failed to fetch')
      },
      0,
    ],
  ])('when %s', async (_name, respond, expired) => {
    // Fail the dial and answer the capability check.
    const fetchMock = vi.fn(async () => respond())
    vi.stubGlobal('WebSocket', RefusedSocket)
    vi.stubGlobal('fetch', fetchMock)

    // Report expiry only for a refused capability, and still fail the stream.
    const onExpired = vi.fn()
    const open = openBoundSocketStream('ws://127.0.0.1:1/res', onExpired)
    await expect(open()).rejects.toThrow('Spacewave connection failed')
    expect(onExpired).toHaveBeenCalledTimes(expired)
    expect(fetchMock).toHaveBeenCalledWith('http://127.0.0.1:1/res', {
      cache: 'no-store',
    })
  })
})
