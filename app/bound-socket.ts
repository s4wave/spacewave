import { WebSocketConn, type OpenStreamFunc } from 'starpc'

// openBoundSocketStream opens streams over a websocket to url. It dials on
// the first stream and again after the socket closes, so the Resource client
// reconnects when the daemon restarts. A web listener that restarts forgets the
// page's capability and refuses every later dial, so onExpired runs when a dial
// fails that way.
export function openBoundSocketStream(
  url: string,
  onExpired: () => void,
): OpenStreamFunc {
  let conn: Promise<WebSocketConn> | null = null
  return async () => {
    conn ??= dialBoundSocket(url).then(
      (next) => {
        next.getSocket().addEventListener('close', () => {
          conn = null
        })
        return next
      },
      async (err: unknown) => {
        conn = null
        if (await isCapabilityExpired(url)) onExpired()
        throw err
      },
    )
    return (await conn).openStream()
  }
}

// isCapabilityExpired reports whether the listener answers url and refuses the
// page's capability. A failed websocket hides its HTTP status, so this asks with
// a plain request. An unreachable listener is not an expired one.
async function isCapabilityExpired(url: string): Promise<boolean> {
  try {
    const resp = await fetch(url.replace(/^ws/, 'http'), { cache: 'no-store' })
    return resp.status === 401
  } catch {
    return false
  }
}

// dialBoundSocket resolves once the websocket to url is open.
async function dialBoundSocket(url: string): Promise<WebSocketConn> {
  const socket = new WebSocket(url)
  socket.binaryType = 'arraybuffer'
  await new Promise<void>((resolve, reject) => {
    socket.addEventListener('open', () => resolve(), { once: true })
    socket.addEventListener(
      'error',
      () => reject(new Error('Spacewave connection failed')),
      { once: true },
    )
  })
  // The adapter uses the shared WHATWG methods, but its dependency types
  // refer to ws.
  return new WebSocketConn(
    socket as unknown as ConstructorParameters<typeof WebSocketConn>[0],
    'outbound',
  )
}
