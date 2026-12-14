import { afterEach, describe, expect, it, vi } from 'vitest'

import {
  EnrollManagedAccountRequest,
  GetApplicationResponse,
} from '@s4wave/core/provider/spacewave/api/application.pb.js'
import {
  PutPeerKeyBundleRequest,
  SigningPayload,
} from '@s4wave/core/provider/spacewave/api/api.pb.js'
import type { PeerKeyBundle } from '@s4wave/net/peer/peer.pb.js'

import {
  ApplicationOperatorClient,
  CloudError,
  PeerKeyRequiredError,
  PeerKeyUploadRefusedError,
  type ApplicationOperatorClientOptions,
} from './application-client.js'

interface CapturedRequest {
  url: string
  init: RequestInit
  body: Uint8Array
}

// makeKeypair generates a real Ed25519 keypair for signature verification.
async function makeKeypair(): Promise<{
  privateKey: CryptoKey
  publicKey: CryptoKey
  rawPublic: Uint8Array
}> {
  const pair = await crypto.subtle.generateKey('Ed25519', true, [
    'sign',
    'verify',
  ])
  const rawPublic = new Uint8Array(
    await crypto.subtle.exportKey('raw', pair.publicKey),
  )
  return { privateKey: pair.privateKey, publicKey: pair.publicKey, rawPublic }
}

// makeClient builds a client whose fetch records the request and replays the
// given response.
function makeClient(
  keypair: Awaited<ReturnType<typeof makeKeypair>>,
  respond: (body: Uint8Array) => Response | Promise<Response>,
): { client: ApplicationOperatorClient; captured: CapturedRequest[] } {
  const captured: CapturedRequest[] = []
  const fetchImpl = vi.fn(
    async (input: RequestInfo | URL, init?: RequestInit) => {
      const signal = init?.signal
      if (signal?.aborted) {
        throw new DOMException('The operation was aborted.', 'AbortError')
      }
      const body = init!.body as Uint8Array
      captured.push({
        url:
          typeof input === 'string'
            ? input
            : input instanceof URL
              ? input.toString()
              : input.url,
        init: init!,
        body,
      })
      return respond(body)
    },
  )
  const options: ApplicationOperatorClientOptions = {
    apiOrigin: 'https://api.example.com',
    signingEnvPrefix: 'spacewave',
    sessionPeerId: '12D3KooWTest',
    sign: async (payload) =>
      new Uint8Array(
        await crypto.subtle.sign(
          'Ed25519',
          keypair.privateKey,
          payload.slice(),
        ),
      ),
    fetch: fetchImpl as unknown as typeof globalThis.fetch,
  }
  return { client: new ApplicationOperatorClient(options), captured }
}

// testBundle stands in for a post-quantum session's self-signed bundle. The
// client forwards it opaquely; the server checks its hash and signature.
const testBundle: PeerKeyBundle = {
  version: 1,
  signingKey: { keyType: 4, data: Uint8Array.from([1, 2, 3]) },
  bundleSignature: Uint8Array.from([9, 8, 7]),
}

// applicationBody is a successful GetApplication response body.
const applicationBody = (): Uint8Array<ArrayBuffer> =>
  new Uint8Array(
    GetApplicationResponse.toBinary({ application: { id: '123' } }),
  )

// errorResponse builds a JSON ErrorResponse with status.
function errorResponse(status: number, code: string): Response {
  return new Response(
    new TextEncoder().encode(JSON.stringify({ code, message: code })),
    { status },
  )
}

// verifySigned checks that req carries a valid compact signature over path.
async function verifySigned(
  keypair: Awaited<ReturnType<typeof makeKeypair>>,
  req: CapturedRequest,
  path: string,
): Promise<void> {
  const headers = new Headers(req.init.headers as HeadersInit)
  expect(headers.get('X-Peer-ID')).toBe('12D3KooWTest')
  expect(headers.get('X-Peer-Key-Bundle')).toBeNull()
  expect(headers.get('X-Peer-PubKey')).toBeNull()
  const payloadBytes = SigningPayload.toBinary({
    envPrefix: 'spacewave',
    method: 'POST',
    path,
    timestampMs: BigInt(headers.get('X-Timestamp') ?? '0'),
    contentLength: BigInt(req.body.length),
    bodyHashHex: headers.get('X-Sw-Hash') ?? '',
    signedHeaders: `content-type=${headers.get('Content-Type')}`,
  })
  const signature = Uint8Array.from(
    atob(headers.get('X-Signature') ?? ''),
    (c) => c.charCodeAt(0),
  )
  expect(
    await crypto.subtle.verify(
      'Ed25519',
      keypair.publicKey,
      signature.slice(),
      payloadBytes.slice(),
    ),
  ).toBe(true)
}

// makeBundleClient builds a post-quantum client whose fetch answers each
// request at its URL path with respond, recording every request.
function makeBundleClient(
  keypair: Awaited<ReturnType<typeof makeKeypair>>,
  respond: (path: string) => Response | Promise<Response>,
  peerKeyBundle: PeerKeyBundle | null = testBundle,
): { client: ApplicationOperatorClient; captured: CapturedRequest[] } {
  const captured: CapturedRequest[] = []
  const fetchImpl = async (input: RequestInfo | URL, init?: RequestInit) => {
    const url =
      typeof input === 'string'
        ? input
        : input instanceof URL
          ? input.toString()
          : input.url
    captured.push({ url, init: init!, body: init!.body as Uint8Array })
    return respond(new URL(url).pathname)
  }
  const client = new ApplicationOperatorClient({
    apiOrigin: 'https://api.example.com',
    signingEnvPrefix: 'spacewave',
    sessionPeerId: '12D3KooWTest',
    sign: async (payload) =>
      new Uint8Array(
        await crypto.subtle.sign(
          'Ed25519',
          keypair.privateKey,
          payload.slice(),
        ),
      ),
    peerKeyBundle: peerKeyBundle ?? undefined,
    fetch: fetchImpl as typeof globalThis.fetch,
  })
  return { client, captured }
}

describe('ApplicationOperatorClient post-quantum send-on-miss', () => {
  it('uploads the bundle once on peer_key_required and resends', async () => {
    const keypair = await makeKeypair()
    let misses = 1
    const { client, captured } = makeBundleClient(keypair, (path) => {
      if (path === '/api/peer/key-bundle') {
        return new Response(new Uint8Array(0), { status: 200 })
      }
      if (misses-- > 0) return errorResponse(401, 'peer_key_required')
      return new Response(applicationBody(), { status: 200 })
    })

    const response = await client.getApplication('app-123')
    expect(response.application?.id).toBe('123')

    // The request, the upload and the resend each carry a compact signature
    // over their own path; the upload carries the bundle in its body.
    expect(captured.map((r) => new URL(r.url).pathname)).toEqual([
      '/api/applications/get',
      '/api/peer/key-bundle',
      '/api/applications/get',
    ])
    await verifySigned(keypair, captured[0], '/api/applications/get')
    await verifySigned(keypair, captured[1], '/api/peer/key-bundle')
    await verifySigned(keypair, captured[2], '/api/applications/get')
    expect(
      PutPeerKeyBundleRequest.fromBinary(captured[1].body).keyBundle,
    ).toEqual(testBundle)
    expect(captured[2].body).toEqual(captured[0].body)

    // A later request whose key the server holds needs no upload.
    await client.getApplication('app-123')
    expect(captured).toHaveLength(4)
  })

  it('stops after a second miss instead of uploading again', async () => {
    const keypair = await makeKeypair()
    const { client, captured } = makeBundleClient(keypair, (path) =>
      path === '/api/peer/key-bundle'
        ? new Response(new Uint8Array(0), { status: 200 })
        : errorResponse(401, 'peer_key_required'),
    )

    const err = await client.getApplication('app-123').catch((e) => e)
    expect(err).toBeInstanceOf(PeerKeyRequiredError)
    expect(err).not.toHaveProperty('statusCode')
    expect(captured.map((r) => new URL(r.url).pathname)).toEqual([
      '/api/applications/get',
      '/api/peer/key-bundle',
      '/api/applications/get',
    ])
  })

  it('never uploads on any other 401', async () => {
    const keypair = await makeKeypair()
    const { client, captured } = makeBundleClient(keypair, () =>
      errorResponse(401, 'invalid_signature'),
    )

    await expect(client.getApplication('app-123')).rejects.toMatchObject({
      statusCode: 401,
      code: 'invalid_signature',
    })
    expect(captured).toHaveLength(1)
  })

  it('reports a miss without a bundle and never uploads', async () => {
    const keypair = await makeKeypair()
    const { client, captured } = makeBundleClient(
      keypair,
      () => errorResponse(401, 'peer_key_required'),
      null,
    )

    await expect(client.getApplication('app-123')).rejects.toBeInstanceOf(
      PeerKeyRequiredError,
    )
    expect(captured).toHaveLength(1)
  })

  it('returns a 401 upload refusal as the request refusal', async () => {
    const keypair = await makeKeypair()
    const { client, captured } = makeBundleClient(keypair, (path) =>
      path === '/api/peer/key-bundle'
        ? errorResponse(401, 'unknown_session')
        : errorResponse(401, 'peer_key_required'),
    )

    const err = await client.getApplication('app-123').catch((e) => e)
    expect(err).toBeInstanceOf(CloudError)
    expect(err).toMatchObject({ statusCode: 401, code: 'unknown_session' })
    expect(captured).toHaveLength(2)
  })

  it('reports any other upload refusal without a status', async () => {
    const keypair = await makeKeypair()
    const { client, captured } = makeBundleClient(keypair, (path) =>
      path === '/api/peer/key-bundle'
        ? errorResponse(400, 'invalid_key_bundle')
        : errorResponse(401, 'peer_key_required'),
    )

    const err = await client.getApplication('app-123').catch((e) => e)
    expect(err).toBeInstanceOf(PeerKeyUploadRefusedError)
    expect(err).toMatchObject({ code: 'invalid_key_bundle' })
    expect(err).not.toHaveProperty('statusCode')
    expect(captured).toHaveLength(2)
  })

  it('shares one upload among concurrent misses', async () => {
    const keypair = await makeKeypair()
    let held = false
    let release!: () => void
    const gate = new Promise<void>((resolve) => (release = resolve))
    const { client, captured } = makeBundleClient(keypair, async (path) => {
      if (path === '/api/peer/key-bundle') {
        await gate
        held = true
        return new Response(new Uint8Array(0), { status: 200 })
      }
      if (!held) return errorResponse(401, 'peer_key_required')
      return new Response(applicationBody(), { status: 200 })
    })

    const all = Promise.all(
      Array.from({ length: 4 }, () => client.getApplication('app-123')),
    )
    await vi.waitFor(() => expect(captured.length).toBeGreaterThanOrEqual(5))
    release()
    const responses = await all
    expect(responses.map((r) => r.application?.id)).toEqual([
      '123',
      '123',
      '123',
      '123',
    ])
    const uploads = captured.filter(
      (r) => new URL(r.url).pathname === '/api/peer/key-bundle',
    )
    expect(uploads).toHaveLength(1)
  })
})

describe('ApplicationOperatorClient', () => {
  const originalFetch = globalThis.fetch

  afterEach(() => {
    globalThis.fetch = originalFetch
    vi.restoreAllMocks()
  })

  it('signs and sends GetApplication with a verifiable Ed25519 signature', async () => {
    const keypair = await makeKeypair()
    const responseBody = new Uint8Array(
      GetApplicationResponse.toBinary({ application: { id: '123' } }),
    )
    const { client, captured } = makeClient(
      keypair,
      () => new Response(responseBody, { status: 200 }),
    )

    const response = await client.getApplication('app-123')

    expect(captured).toHaveLength(1)
    const req = captured[0]
    expect(req.url).toBe('https://api.example.com/api/applications/get')
    expect(req.init.method).toBe('POST')
    expect(req.init.redirect).toBe('manual')

    const headers = new Headers(req.init.headers as HeadersInit)
    expect(headers.get('Content-Type')).toBe('application/octet-stream')
    expect(headers.get('Accept')).toBe('application/octet-stream')
    expect(headers.get('X-Peer-ID')).toBe('12D3KooWTest')
    // Go sets the header to the bare sorted key list (strings.Join(keys, ",")),
    // while the payload carries "key=value" pairs.
    expect(headers.get('X-Signed-Headers')).toBe('content-type')

    // Reconstruct the signed payload from the request itself, exactly like the
    // Go server does, and verify the Ed25519 signature with the real public key.
    const payload = {
      envPrefix: 'spacewave',
      method: 'POST',
      path: '/api/applications/get',
      timestampMs: BigInt(headers.get('X-Timestamp') ?? '0'),
      contentLength: BigInt(req.body.length),
      bodyHashHex: headers.get('X-Sw-Hash') ?? '',
      signedHeaders: `content-type=${headers.get('Content-Type')}`,
    }
    // The payload's signed_headers must be "key=value" pairs, independent of
    // the X-Signed-Headers header format.
    const payloadBytes = SigningPayload.toBinary(payload)
    const signature = Uint8Array.from(
      atob(headers.get('X-Signature') ?? ''),
      (c) => c.charCodeAt(0),
    )
    const valid = await crypto.subtle.verify(
      'Ed25519',
      keypair.publicKey,
      signature.slice(),
      payloadBytes.slice(),
    )
    expect(valid).toBe(true)

    // The decoded response must round-trip through the generated codec.
    expect(response.application?.id).toBe('123')
  })

  it('encodes EnrollManagedAccountRequest identically to the Go MarshalVT contract', async () => {
    const keypair = await makeKeypair()
    const { client, captured } = makeClient(
      keypair,
      () => new Response(new Uint8Array(0), { status: 200 }),
    )

    const request = EnrollManagedAccountRequest.create({
      enrollment: {
        applicationId: 'app-123',
        issuer: 'https://id.example.com',
        subject: 'user-42',
        keypairPeerId: '12D3KooWGOLDEN',
        expectedApplicationRevision: BigInt(7),
      },
      signature: Uint8Array.from([1, 2, 3, 4, 5]),
    })
    await client.enrollManagedAccount(request)

    const goHex =
      '0a3c0a076170702d313233121668747470733a2f2f69642e6578616d706c652e636f6d1a07757365722d3432220e313244334b6f6f57474f4c44454e280712050102030405'
    const expected = new Uint8Array(
      goHex.match(/.{2}/g)!.map((h) => parseInt(h, 16)),
    )
    expect(captured[0].body).toEqual(expected)
  })

  it('propagates cancellation from the AbortSignal', async () => {
    const keypair = await makeKeypair()
    const controller = new AbortController()
    const { client } = makeClient(keypair, () => {
      throw new Error('should not reach response')
    })

    const promise = client.getApplication('app-123', controller.signal)
    controller.abort()
    await expect(promise).rejects.toThrow()
  })

  it('accepts http loopback origins for local development', () => {
    const client = new ApplicationOperatorClient({
      apiOrigin: 'http://127.0.0.1:8787',
      signingEnvPrefix: 'spacewave',
      sessionPeerId: '12D3KooWTest',
      sign: async () => new Uint8Array(64),
    })
    expect(client).toBeInstanceOf(ApplicationOperatorClient)
  })

  it('rejects apiOrigin with path, query, credentials, or plain http', () => {
    const base: ApplicationOperatorClientOptions = {
      apiOrigin: 'https://api.example.com',
      signingEnvPrefix: 'spacewave',
      sessionPeerId: '12D3KooWTest',
      sign: async () => new Uint8Array(64),
    }
    for (const bad of [
      'https://api.example.com/base/path',
      'https://api.example.com/?x=1',
      'https://user:pass@api.example.com',
      'ftp://api.example.com',
      'http://api.example.com',
      'not a url',
    ]) {
      expect(
        () => new ApplicationOperatorClient({ ...base, apiOrigin: bad }),
      ).toThrow()
    }
  })

  it('rejects a redirect response instead of following it', async () => {
    const keypair = await makeKeypair()
    const { client, captured } = makeClient(
      keypair,
      () =>
        new Response(null, {
          status: 302,
          headers: {
            Location: 'https://evil.example.com/api/applications/get',
          },
        }),
    )

    await expect(client.getApplication('app-123')).rejects.toMatchObject({
      statusCode: 302,
    })
    // Only the original request must have been sent. The redirect was not
    // followed.
    expect(captured).toHaveLength(1)
  })

  it('invokes the default fetch with globalThis as its receiver', async () => {
    // The Worker fetch requires globalThis as its receiver: it throws a
    // TypeError otherwise. Stand in for it to prove the client binds the
    // default fetch without changing injected-fetch semantics.
    const originalFetch = globalThis.fetch
    const strictFetch = function (
      this: typeof globalThis,
      _input: RequestInfo | URL,
      _init?: RequestInit,
    ): Promise<Response> {
      if (this !== globalThis) {
        throw new TypeError('Illegal invocation')
      }
      return Promise.resolve(
        new Response(
          new Uint8Array(
            GetApplicationResponse.toBinary({ application: { id: '123' } }),
          ),
          { status: 200 },
        ),
      )
    }
    globalThis.fetch = strictFetch as typeof globalThis.fetch
    const client = new ApplicationOperatorClient({
      apiOrigin: 'https://api.example.com',
      signingEnvPrefix: 'spacewave',
      sessionPeerId: '12D3KooWTest',
      sign: async () => new Uint8Array(64),
    })
    globalThis.fetch = originalFetch

    const response = await client.getApplication('app-123')
    expect(response.application?.id).toBe('123')
  })

  it('rejects non-2xx responses with the parsed cloud error', async () => {
    const keypair = await makeKeypair()
    const errorBody = new TextEncoder().encode(
      JSON.stringify({
        code: 'not_authorized',
        message: 'nope',
        retryable: false,
      }),
    )
    const { client } = makeClient(
      keypair,
      () => new Response(errorBody, { status: 403 }),
    )

    await expect(client.getApplication('app-123')).rejects.toMatchObject({
      statusCode: 403,
      code: 'not_authorized',
    })
  })
})
