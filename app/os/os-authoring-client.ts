import { sha256 } from '@noble/hashes/sha2.js'
import { bytesToHex } from '@noble/hashes/utils.js'
import { DomainCatalog } from '@go/github.com/s4wave/spacewave/os/kconfig/kconfig.pb.js'
import type {
  GetCatalogChunk,
  GetCatalogRequest,
  GetCatalogResponse,
} from '@go/github.com/s4wave/spacewave/os/workspace/authoring.pb.js'
import {
  WorkspaceAuthoringServiceClient,
  type WorkspaceAuthoringService,
} from '@go/github.com/s4wave/spacewave/os/workspace/authoring_srpc.pb.js'
import type { Space } from '@s4wave/sdk/space/space.js'

/** MAX_CATALOG_CHUNK_BYTES bounds one incoming StreamCatalog chunk (1 MiB). */
export const MAX_CATALOG_CHUNK_BYTES = 1024 * 1024

/** MAX_CATALOG_TOTAL_BYTES bounds total reconstructed catalog bytes (64 MiB). */
export const MAX_CATALOG_TOTAL_BYTES = 64 * 1024 * 1024

/** MAX_CATALOG_CHUNKS bounds the number of chunks in one catalog stream. */
const MAX_CATALOG_CHUNKS = 4096

const LOWER_HEX_SHA256 = /^[0-9a-f]{64}$/

/**
 * SpaceAuthoringTransport is the minimal subset of a mounted Space resource
 * needed to bind a Space-scoped WorkspaceAuthoringService StarPC client.
 */
export type SpaceAuthoringTransport = Pick<Space, 'client' | 'released'>

/**
 * reconstructCatalogStream reads an ordered, bounded StreamCatalog chunk stream
 * and reconstructs the complete, uncompacted DomainCatalog with SHA-256 and
 * catalog_digest verification. Any ordering, header, size, EOF, or digest
 * violation fails closed.
 */
export async function reconstructCatalogStream(
  stream: AsyncIterable<GetCatalogChunk>,
): Promise<GetCatalogResponse> {
  let initialized = false
  let done = false
  let nextIndex = 0
  let totalChunks = 0
  let totalBytes = 0
  let payloadSha256 = ''
  let catalogDigest = ''
  let buf: Uint8Array | null = null
  let written = 0

  for await (const chunk of stream) {
    if (done) {
      throw new Error(
        `invalid catalog chunk stream: unexpected chunk ${chunk.chunkIndex ?? 0} after eof`,
      )
    }

    const chunkTotalChunks = chunk.totalChunks ?? 0
    const chunkTotalBytes = chunk.totalBytes ?? 0n
    const chunkPayloadSha = (chunk.payloadSha256 ?? '').trim()
    const chunkCatalogDigest = chunk.catalogDigest ?? ''

    if (!initialized) {
      if (
        !Number.isInteger(chunkTotalChunks) ||
        chunkTotalChunks < 1 ||
        chunkTotalChunks > MAX_CATALOG_CHUNKS
      ) {
        throw new Error(
          `invalid catalog chunk stream: total_chunks ${chunkTotalChunks} out of bounds [1..${MAX_CATALOG_CHUNKS}]`,
        )
      }
      if (
        chunkTotalBytes <= 0n ||
        chunkTotalBytes > BigInt(MAX_CATALOG_TOTAL_BYTES)
      ) {
        throw new Error(
          `invalid catalog chunk stream: total_bytes ${chunkTotalBytes.toString()} out of bounds [1..${MAX_CATALOG_TOTAL_BYTES}]`,
        )
      }
      if (!LOWER_HEX_SHA256.test(chunkPayloadSha)) {
        throw new Error(
          `invalid catalog chunk stream: invalid payload_sha256 "${chunkPayloadSha}"`,
        )
      }
      initialized = true
      totalChunks = chunkTotalChunks
      totalBytes = Number(chunkTotalBytes)
      payloadSha256 = chunkPayloadSha
      catalogDigest = chunkCatalogDigest
      buf = new Uint8Array(totalBytes)
    } else {
      if (chunkTotalChunks !== totalChunks) {
        throw new Error(
          `invalid catalog chunk stream: total_chunks changed from ${totalChunks} to ${chunkTotalChunks}`,
        )
      }
      if (chunkTotalBytes !== BigInt(totalBytes)) {
        throw new Error(
          `invalid catalog chunk stream: total_bytes changed from ${totalBytes} to ${chunkTotalBytes.toString()}`,
        )
      }
      if (chunkPayloadSha !== payloadSha256) {
        throw new Error(
          'invalid catalog chunk stream: payload_sha256 changed mid-stream',
        )
      }
      if (chunkCatalogDigest !== catalogDigest) {
        throw new Error(
          'invalid catalog chunk stream: catalog_digest changed mid-stream',
        )
      }
    }

    const idx = chunk.chunkIndex ?? 0
    if (idx !== nextIndex) {
      throw new Error(
        `invalid catalog chunk stream: out-of-order chunk index ${idx}, expected ${nextIndex}`,
      )
    }
    const wantEof = idx === totalChunks - 1
    if ((chunk.eof ?? false) !== wantEof) {
      throw new Error(
        `invalid catalog chunk stream: chunk ${idx}/${totalChunks} eof=${String(chunk.eof ?? false)}, expected ${String(wantEof)}`,
      )
    }
    const data = chunk.data
    if (
      !data ||
      data.byteLength === 0 ||
      data.byteLength > MAX_CATALOG_CHUNK_BYTES
    ) {
      throw new Error(
        `invalid catalog chunk stream: chunk ${idx} size ${data?.byteLength ?? 0} out of bounds [1..${MAX_CATALOG_CHUNK_BYTES}]`,
      )
    }
    if (written + data.byteLength > totalBytes) {
      throw new Error(
        `invalid catalog chunk stream: chunk ${idx} overflows total_bytes ${totalBytes}`,
      )
    }

    buf!.set(data, written)
    written += data.byteLength
    nextIndex += 1
    if (wantEof) {
      done = true
    }
  }

  if (!initialized || !done || !buf || nextIndex !== totalChunks) {
    throw new Error(
      `invalid catalog chunk stream: truncated stream (received ${nextIndex}/${totalChunks} chunks)`,
    )
  }
  if (written !== totalBytes) {
    throw new Error(
      `invalid catalog chunk stream: byte count mismatch (received ${written}, expected ${totalBytes})`,
    )
  }

  const gotSha = bytesToHex(sha256(buf))
  if (gotSha !== payloadSha256) {
    throw new Error(
      `invalid catalog chunk stream: payload sha256 mismatch (got ${gotSha}, want ${payloadSha256})`,
    )
  }

  let catalog: DomainCatalog
  try {
    catalog = DomainCatalog.fromBinary(buf)
  } catch (err) {
    throw new Error(
      `invalid catalog chunk stream: failed to decode DomainCatalog: ${err instanceof Error ? err.message : String(err)}`,
      { cause: err },
    )
  }
  if (catalogDigest !== '' && (catalog.catalogDigest ?? '') !== catalogDigest) {
    throw new Error(
      `invalid catalog chunk stream: catalog_digest mismatch (decoded "${catalog.catalogDigest ?? ''}", header "${catalogDigest}")`,
    )
  }

  return { catalog }
}

/**
 * createOSAuthoringClient creates a Space-scoped WorkspaceAuthoringService
 * StarPC client over the mounted Space's existing authenticated Resource
 * transport, routing GetCatalog through lossless bounded StreamCatalog
 * reconstruction so >10 MB Linux catalogs arrive with zero dropped fields.
 */
export function createOSAuthoringClient(
  space: SpaceAuthoringTransport | null | undefined,
): WorkspaceAuthoringService | null {
  if (!space || space.released || !space.client) {
    return null
  }
  const raw = new WorkspaceAuthoringServiceClient(space.client)
  return {
    ImportProject: raw.ImportProject,
    PreviewLayers: raw.PreviewLayers,
    GetCatalog: (
      request: GetCatalogRequest,
      abortSignal?: AbortSignal,
    ): Promise<GetCatalogResponse> =>
      reconstructCatalogStream(raw.StreamCatalog(request, abortSignal)),
    StreamCatalog: raw.StreamCatalog,
    ResolveDraft: raw.ResolveDraft,
    SaveDraft: raw.SaveDraft,
    WatchAuthoringState: raw.WatchAuthoringState,
  }
}
