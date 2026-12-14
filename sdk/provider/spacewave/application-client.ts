import type { Message, MessageType } from '@aptre/protobuf-es-lite/message'

import {
  EnrollManagedAccountRequest,
  EnrollManagedAccountResponse,
  GetApplicationRequest,
  GetApplicationResponse,
} from '@s4wave/core/provider/spacewave/api/application.pb.js'
import {
  ErrorResponse,
  PutPeerKeyBundleRequest,
  SigningPayload,
} from '@s4wave/core/provider/spacewave/api/api.pb.js'
import type { PeerKeyBundle } from '@s4wave/net/peer/peer.pb.js'

// maxResponseBodySize is the maximum HTTP response body size (10 MiB).
const maxResponseBodySize = 10 * 1024 * 1024

// peerKeyBundlePath is the route a post-quantum signer uploads its
// PeerKeyBundle to, matching reqsig.PeerKeyBundlePath.
const peerKeyBundlePath = '/api/peer/key-bundle'

// codePeerKeyRequired is the error code of the 401 answering a request whose
// post-quantum signing key the server does not hold.
const codePeerKeyRequired = 'peer_key_required'

// maxKeyUploadSends bounds the sends of one request, as in the Go signer.
const maxKeyUploadSends = 3

// CloudError is a structured error returned by the Spacewave cloud API.
// Message text comes from the server's ErrorResponse and never contains
// local credential material.
export class CloudError extends Error {
  public readonly statusCode: number
  public readonly code?: string
  public readonly retryable?: boolean
  public readonly retryAfterSeconds?: number

  public constructor(
    statusCode: number,
    code?: string,
    message?: string,
    retryable?: boolean,
    retryAfterSeconds?: number,
  ) {
    super(`${statusCode} ${code ?? 'unknown'}: ${message ?? 'request failed'}`)
    this.name = 'CloudError'
    this.statusCode = statusCode
    this.code = code
    this.retryable = retryable
    this.retryAfterSeconds = retryAfterSeconds
  }
}

// PeerKeyRequiredError reports a request the server refused because it does
// not hold the session's post-quantum signing key, after the client's own
// bundle upload or without a bundle to upload. It carries no HTTP status, so
// a caller never takes a key cache miss for a refused credential.
export class PeerKeyRequiredError extends Error {
  public constructor() {
    super('peer key required: the server does not hold the signing key')
    this.name = 'PeerKeyRequiredError'
  }
}

// PeerKeyUploadRefusedError reports a key bundle upload the server refused
// with a status other than 401. It carries the server's code but not its
// status, so a caller never takes it for a refusal of its own credential.
export class PeerKeyUploadRefusedError extends Error {
  public readonly code?: string
  public readonly retryable?: boolean
  public readonly retryAfterSeconds?: number

  public constructor(refusal: CloudError) {
    super(`peer key bundle upload refused: ${refusal.code ?? 'unknown'}`)
    this.name = 'PeerKeyUploadRefusedError'
    this.code = refusal.code
    this.retryable = refusal.retryable
    this.retryAfterSeconds = refusal.retryAfterSeconds
  }
}

// SigningFn signs the exact binary payload. Key custody remains with the
// caller.
export type SigningFn = (
  payload: Uint8Array,
  signal?: AbortSignal,
) => Promise<Uint8Array>

// ApplicationOperatorClientOptions configures the ApplicationOperatorClient.
export interface ApplicationOperatorClientOptions {
  // apiOrigin is the cloud API origin, e.g. "https://api.spacewave.dev".
  apiOrigin: string
  // signingEnvPrefix is the environment prefix carried in signed payloads.
  signingEnvPrefix: string
  // sessionPeerId is the base58 peer ID of the operator session, sent as X-Peer-ID.
  sessionPeerId: string
  // sign signs the serialized SigningPayload. Keys are never handed to this
  // client.
  sign: SigningFn
  // peerKeyBundle is the self-signed PeerKeyBundle of a post-quantum session.
  // Requests name the signer by peer ID alone; on 401 peer_key_required the
  // client uploads this bundle once and resends. Omit it for an Ed25519
  // session, whose peer ID embeds its key.
  peerKeyBundle?: PeerKeyBundle
  // fetch overrides the global fetch implementation (for tests).
  fetch?: typeof globalThis.fetch
}

// bytesToHex renders bytes as lowercase hex.
function bytesToHex(bytes: Uint8Array): string {
  return Array.from(bytes, (b) => b.toString(16).padStart(2, '0')).join('')
}

// sha256Hex hashes the request body and hex-encodes the digest.
async function sha256Hex(body: Uint8Array): Promise<string> {
  const digest = await crypto.subtle.digest('SHA-256', body.slice().buffer)
  return bytesToHex(new Uint8Array(digest))
}

// uint8ArrayToBase64 encodes bytes using standard base64.
function uint8ArrayToBase64(bytes: Uint8Array): string {
  let binary = ''
  for (const b of bytes) binary += String.fromCharCode(b)
  return btoa(binary)
}

// parseCloudError decodes a JSON ErrorResponse body into a CloudError.
// Malformed bodies degrade to a status-only error rather than failing the call.
function parseCloudError(statusCode: number, body: Uint8Array): CloudError {
  try {
    const resp = ErrorResponse.fromJsonString(new TextDecoder().decode(body))
    return new CloudError(
      statusCode,
      resp.code,
      resp.message,
      resp.retryable,
      resp.retryAfterSeconds,
    )
  } catch {
    return new CloudError(statusCode)
  }
}

// readBoundedBody reads the response body with a size limit.
// Returns an error if the body exceeds maxResponseBodySize.
async function readBoundedBody(response: Response): Promise<Uint8Array> {
  const reader = response.body?.getReader()
  if (!reader) return new Uint8Array(0)
  const chunks: Uint8Array[] = []
  let total = 0
  try {
    for (;;) {
      const { done, value } = await reader.read()
      if (done) break
      total += value.length
      if (total > maxResponseBodySize) {
        await reader.cancel()
        throw new Error('response body exceeds maximum size')
      }
      chunks.push(value)
    }
  } finally {
    reader.releaseLock()
  }
  const out = new Uint8Array(total)
  let offset = 0
  for (const chunk of chunks) {
    out.set(chunk, offset)
    offset += chunk.length
  }
  return out
}

// validateOrigin enforces an absolute origin: https, or http on loopback for
// local development. No credentials, path, query, or fragment.
function validateOrigin(value: string): string {
  let url: URL
  try {
    url = new URL(value)
  } catch {
    throw new Error('apiOrigin is not an absolute URL')
  }
  const isLoopback =
    url.hostname === 'localhost' ||
    url.hostname === '[::1]' ||
    /^127(?:\.\d{1,3}){3}$/.test(url.hostname)
  if (url.protocol !== 'https:' && !(url.protocol === 'http:' && isLoopback)) {
    throw new Error('apiOrigin must use https or http on loopback')
  }
  if (
    url.username !== '' ||
    url.password !== '' ||
    (url.pathname !== '/' && url.pathname !== '') ||
    url.search !== '' ||
    url.hash !== ''
  ) {
    throw new Error(
      'apiOrigin must be a bare origin without path, query, or credentials',
    )
  }
  return url.origin
}

// ApplicationOperatorClient performs signed cloud API calls for application
// operators over the shared proto-binary HTTP contract.
//
// The signed payload is the deterministic proto binary of
// provider.spacewave.api.SigningPayload. Keys are held by the caller-supplied
// sign callback, never by this client. Every request carries only the peer
// ID, never key headers; a post-quantum session uploads its bundle when the
// server answers peer_key_required, costing one extra round trip per cache
// miss on the server.
export class ApplicationOperatorClient {
  private readonly apiOrigin: string
  private readonly signingEnvPrefix: string
  private readonly sessionPeerId: string
  private readonly sign: SigningFn
  private readonly peerKeyBundle?: PeerKeyBundle
  private readonly fetchImpl: typeof globalThis.fetch
  // keyUpload is the bundle upload in flight, shared by concurrent misses.
  private keyUpload?: Promise<void>

  public constructor(options: ApplicationOperatorClientOptions) {
    this.apiOrigin = validateOrigin(options.apiOrigin)
    this.signingEnvPrefix = options.signingEnvPrefix
    this.sessionPeerId = options.sessionPeerId
    this.sign = options.sign
    this.peerKeyBundle = options.peerKeyBundle

    // fetchImpl binds the default fetch to globalThis. The Worker fetch
    // requires globalThis as its receiver.
    this.fetchImpl = options.fetch ?? globalThis.fetch.bind(globalThis)
  }

  // getApplication reads a product registration visible to this session's account.
  public async getApplication(
    applicationId: string,
    signal?: AbortSignal,
  ): Promise<GetApplicationResponse> {
    const request: GetApplicationRequest = { applicationId }
    return this.postBinary(
      '/api/applications/get',
      GetApplicationRequest,
      GetApplicationResponse,
      request,
      signal,
    )
  }

  // enrollManagedAccount submits the independently signed credential proof
  // after the application's verified login.
  public async enrollManagedAccount(
    request: EnrollManagedAccountRequest,
    signal?: AbortSignal,
  ): Promise<EnrollManagedAccountResponse> {
    return this.postBinary(
      '/api/applications/accounts/enroll',
      EnrollManagedAccountRequest,
      EnrollManagedAccountResponse,
      request,
      signal,
    )
  }

  // postBinary signs and executes a POST with proto-binary content, returning
  // the decoded response message. On 401 peer_key_required it uploads the
  // session's key bundle and signs and sends again: at most one upload of its
  // own and three sends, as reqsig.DoWithKeyUpload does in Go.
  private async postBinary<Req extends Message<Req>, Res extends Message<Res>>(
    path: string,
    requestType: MessageType<Req>,
    responseType: MessageType<Res>,
    request: Req,
    signal?: AbortSignal,
  ): Promise<Res> {
    const body = requestType.toBinary(request)
    let uploaded = false
    for (let sends = 1; ; sends++) {
      const { status, bytes } = await this.sendSigned(path, body, signal)
      if (status >= 200 && status < 300) {
        return responseType.fromBinary(bytes)
      }
      const refusal = parseCloudError(status, bytes)
      if (status !== 401 || refusal.code !== codePeerKeyRequired) {
        throw refusal
      }
      const bundle = this.peerKeyBundle
      if (!bundle || uploaded || sends === maxKeyUploadSends) {
        throw new PeerKeyRequiredError()
      }
      uploaded = await this.uploadKeyBundle(bundle, signal)
    }
  }

  // uploadKeyBundle uploads bundle, or waits for the upload already in
  // flight, and reports whether this call ran the upload. A joined upload
  // that failed for any reason but a 401 refusal is run again here, since
  // its holder may have been cancelled.
  private async uploadKeyBundle(
    bundle: PeerKeyBundle,
    signal?: AbortSignal,
  ): Promise<boolean> {
    const running = this.keyUpload
    if (running) {
      try {
        await running
        return false
      } catch (err) {
        if (err instanceof CloudError) throw err
        signal?.throwIfAborted()
      }
    }
    const upload = this.putKeyBundle(bundle, signal).finally(() => {
      if (this.keyUpload === upload) this.keyUpload = undefined
    })
    this.keyUpload = upload
    await upload
    return true
  }

  // putKeyBundle posts bundle to peerKeyBundlePath. A 401 refusal, such as
  // an unregistered session, is thrown as the CloudError the caller's own
  // request would meet; any other refusal is a PeerKeyUploadRefusedError.
  private async putKeyBundle(
    bundle: PeerKeyBundle,
    signal?: AbortSignal,
  ): Promise<void> {
    const body = PutPeerKeyBundleRequest.toBinary({ keyBundle: bundle })
    const { status, bytes } = await this.sendSigned(
      peerKeyBundlePath,
      body,
      signal,
    )
    if (status >= 200 && status < 300) return
    const refusal = parseCloudError(status, bytes)
    if (status === 401) throw refusal
    throw new PeerKeyUploadRefusedError(refusal)
  }

  // sendSigned signs and sends one POST of body to path, returning the
  // status and bounded body. Signed headers bind content-type, path,
  // timestamp, content length, and body hash exactly as the Go client does.
  // It sends the peer ID alone, never key headers.
  private async sendSigned(
    path: string,
    body: Uint8Array,
    signal?: AbortSignal,
  ): Promise<{ status: number; bytes: Uint8Array }> {
    const bodyHashHex = await sha256Hex(body)
    const timestampMs = BigInt(Date.now())
    const payload = SigningPayload.toBinary({
      envPrefix: this.signingEnvPrefix,
      method: 'POST',
      path,
      timestampMs,
      contentLength: BigInt(body.length),
      bodyHashHex,
      signedHeaders: 'content-type=application/octet-stream',
    })
    const signature = await this.sign(payload, signal)
    const headers: Record<string, string> = {
      'Content-Type': 'application/octet-stream',
      Accept: 'application/octet-stream',
      'X-Peer-ID': this.sessionPeerId,
      'X-Timestamp': timestampMs.toString(),
      'X-Sw-Hash': bodyHashHex,
      'X-Signature': uint8ArrayToBase64(signature),
      'X-Signed-Headers': 'content-type',
    }

    const response = await this.fetchImpl(
      new URL(path, this.apiOrigin).toString(),
      {
        method: 'POST',
        headers,
        body: body.slice() as BodyInit,
        // Never forward signed requests across redirects. Manual mode also
        // works in workerd, which does not implement redirect: 'error'.
        redirect: 'manual',
        signal,
      },
    )

    return { status: response.status, bytes: await readBoundedBody(response) }
  }
}
