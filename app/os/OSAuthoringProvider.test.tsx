import { use } from 'react'
import { afterEach, describe, expect, it, vi } from 'vitest'
import { cleanup, render } from '@testing-library/react'
import { sha256 } from '@noble/hashes/sha2.js'
import { bytesToHex } from '@noble/hashes/utils.js'
import type { Client as SRPCClient, ProtoRpc } from 'starpc'

import {
  DomainCatalog,
  KconfigDomain,
} from '@go/github.com/s4wave/spacewave/os/kconfig/kconfig.pb.js'
import {
  GetCatalogChunk,
  ImportProjectRequest,
  ImportProjectResponse,
  ResolveDraftRequest,
  ResolveDraftResponse,
  SaveDraftRequest,
  SaveDraftResponse,
  WorkspaceAuthoringState,
} from '@go/github.com/s4wave/spacewave/os/workspace/authoring.pb.js'
import {
  WorkspaceAuthoringServiceServiceName,
  type WorkspaceAuthoringService,
} from '@go/github.com/s4wave/spacewave/os/workspace/authoring_srpc.pb.js'

import {
  createOSAuthoringClient,
  MAX_CATALOG_CHUNK_BYTES,
  MAX_CATALOG_TOTAL_BYTES,
  reconstructCatalogStream,
} from './os-authoring-client.js'
import { OSAuthoringContext } from './os-authoring-context.js'
import { OSAuthoringProvider } from './OSAuthoringProvider.js'

// encodeCatalogChunks splits a DomainCatalog into valid ordered GetCatalogChunk
// frames matching the Go SendCatalogChunks wire format.
function encodeCatalogChunks(
  catalog: DomainCatalog,
  chunkSize: number,
): GetCatalogChunk[] {
  const raw = DomainCatalog.toBinary(catalog)
  const payloadSha256 = bytesToHex(sha256(raw))
  const totalChunks = Math.ceil(raw.byteLength / chunkSize)
  const chunks: GetCatalogChunk[] = []
  for (let idx = 0; idx < totalChunks; idx += 1) {
    const start = idx * chunkSize
    const end = Math.min(start + chunkSize, raw.byteLength)
    chunks.push(
      GetCatalogChunk.create({
        chunkIndex: idx,
        totalChunks,
        totalBytes: BigInt(raw.byteLength),
        payloadSha256,
        catalogDigest: catalog.catalogDigest ?? '',
        data: raw.subarray(start, end),
        eof: idx === totalChunks - 1,
      }),
    )
  }
  return chunks
}

// asyncFrom yields items from an array as an AsyncIterable.
async function* asyncFrom<T>(items: T[]): AsyncIterable<T> {
  for (const item of items) {
    yield item
  }
}

// createMockSpaceTransport builds a Space-scoped StarPC transport stub that
// records every RPC invocation and routes unary/streaming calls.
function createMockSpaceTransport(opts?: {
  onUnary?: (
    service: string,
    method: string,
    data: Uint8Array,
  ) => Promise<Uint8Array>
  onStream?: (
    service: string,
    method: string,
    data: Uint8Array,
  ) => AsyncIterable<Uint8Array>
}) {
  const calls: Array<{ service: string; method: string; data: Uint8Array }> = []
  const rpc: ProtoRpc = {
    request: vi.fn(
      async (service: string, method: string, data: Uint8Array) => {
        calls.push({ service, method, data })
        if (opts?.onUnary) {
          return await opts.onUnary(service, method, data)
        }
        return new Uint8Array()
      },
    ),
    serverStreamingRequest: vi.fn(
      (service: string, method: string, data: Uint8Array) => {
        calls.push({ service, method, data })
        if (opts?.onStream) {
          return opts.onStream(service, method, data)
        }
        return (async function* () {})()
      },
    ),
    clientStreamingRequest: vi.fn(),
    bidirectionalStreamingRequest: vi.fn(),
  }
  return {
    calls,
    space: {
      client: rpc as unknown as SRPCClient,
      released: false,
    },
  }
}

describe('OSAuthoringProvider', () => {
  afterEach(() => {
    cleanup()
  })

  it('returns null when space is missing or released', () => {
    expect(createOSAuthoringClient(null)).toBeNull()
    expect(createOSAuthoringClient(undefined)).toBeNull()
    const { space } = createMockSpaceTransport()
    expect(
      createOSAuthoringClient({ client: space.client, released: true }),
    ).toBeNull()
  })

  it('provides null before a Space mounts and binds without issuing RPCs on mount', () => {
    let observed: WorkspaceAuthoringService | null = null
    function Probe() {
      observed = use(OSAuthoringContext)
      return null
    }

    const { rerender } = render(
      <OSAuthoringProvider space={null}>
        <Probe />
      </OSAuthoringProvider>,
    )
    expect(observed).toBeNull()

    const first = createMockSpaceTransport()
    rerender(
      <OSAuthoringProvider space={first.space}>
        <Probe />
      </OSAuthoringProvider>,
    )
    expect(observed).not.toBeNull()
    expect(first.calls).toHaveLength(0)

    const firstService = observed
    // Switching to another mounted Space replaces the client cleanly.
    const second = createMockSpaceTransport()
    rerender(
      <OSAuthoringProvider space={second.space}>
        <Probe />
      </OSAuthoringProvider>,
    )
    expect(observed).not.toBeNull()
    expect(observed).not.toBe(firstService)
    expect(second.calls).toHaveLength(0)
  })

  it('routes import, streamed catalog, resolve, save, watch, stale, and denied errors over Space StarPC', async () => {
    let activeRevision = 0n
    const fullCatalog = DomainCatalog.create({
      domain: KconfigDomain.LINUX,
      catalogDigest: 'linux-7.3.9-full-digest',
      menus: [
        {
          id: 'net',
          title: 'Networking support',
          isMenu: true,
          visible: true,
          menuPath: ['Networking support'],
          sourceFile: 'net/Kconfig',
          sourceLine: 5,
        },
      ],
      symbols: [
        {
          name: 'CONFIG_WIREGUARD',
          prompt: 'WireGuard secure network tunnel',
          help: 'Full kernel WireGuard help prose preserved losslessly across StreamCatalog chunks.',
          menuPath: ['Device Drivers', 'Network device support', 'WireGuard'],
          sourceFile: 'drivers/net/Kconfig',
          sourceLine: 118,
          effectiveValue: 'm',
          baselineValue: 'n',
          visible: true,
          changeable: true,
          dependsExpr: 'NET && INET',
          prerequisites: [
            {
              symbolName: 'CONFIG_NET',
              currentValue: 'y',
              requiredValue: 'y',
              satisfied: true,
              prompt: 'Networking support',
            },
          ],
        },
      ],
    })
    const catalogChunks = encodeCatalogChunks(fullCatalog, 64)
    expect(catalogChunks.length).toBeGreaterThan(3)

    const transport = createMockSpaceTransport({
      onUnary: async (service, method, data) => {
        expect(service).toBe(WorkspaceAuthoringServiceServiceName)
        switch (method) {
          case 'ImportProject': {
            const req = ImportProjectRequest.fromBinary(data)
            if (req.sourceRoot?.startsWith('/')) {
              throw new Error(
                'authoring bridge: host filesystem paths are forbidden',
              )
            }
            return ImportProjectResponse.toBinary(
              ImportProjectResponse.create({
                state: {
                  workspaceKey: req.workspaceKey,
                  committedRevision: 0n,
                  activeDraftRevision: 0n,
                  workspace: {
                    name: 'qemu',
                    board: 'intel/x64',
                    skiffosSourceKey: 'os/sources/skiffos',
                    skiffosRevision: 'deadbeef',
                  },
                },
              }),
            )
          }
          case 'ResolveDraft': {
            const req = ResolveDraftRequest.fromBinary(data)
            const rev = req.draftRevision ?? 0n
            if (rev < activeRevision) {
              return ResolveDraftResponse.toBinary(
                ResolveDraftResponse.create({
                  solveState: {
                    draftRevision: rev,
                    state: {
                      case: 'stale',
                      value: {
                        reason: 'superseded by newer draft revision',
                        lastResolvedRevision: activeRevision,
                      },
                    },
                  },
                }),
              )
            }
            activeRevision = rev
            return ResolveDraftResponse.toBinary(
              ResolveDraftResponse.create({
                solveState: {
                  draftRevision: rev,
                  state: {
                    case: 'resolved',
                    value: {
                      canSave: true,
                      linux: {
                        domain: KconfigDomain.LINUX,
                        draftRevision: rev,
                        effectiveConfigDigest: 'linux-digest-1',
                        roundtripConfigDigest: 'linux-digest-1',
                        roundtripVerified: true,
                        minimalFragment: 'CONFIG_WIREGUARD=m\n',
                      },
                    },
                  },
                },
              }),
            )
          }
          case 'SaveDraft': {
            const req = SaveDraftRequest.fromBinary(data)
            if ((req.draftRevision ?? 0n) !== activeRevision) {
              throw new Error('authoring: stale draft revision')
            }
            return SaveDraftResponse.toBinary(
              SaveDraftResponse.create({
                saved: true,
                state: {
                  workspaceKey: req.workspaceKey,
                  committedRevision: (req.expectedCommittedRevision ?? 0n) + 1n,
                  activeDraftRevision: activeRevision,
                },
              }),
            )
          }
          default:
            throw new Error(`unexpected unary method ${method}`)
        }
      },
      onStream: (service, method) => {
        expect(service).toBe(WorkspaceAuthoringServiceServiceName)
        if (method === 'StreamCatalog') {
          return (async function* () {
            for (const chunk of catalogChunks) {
              yield GetCatalogChunk.toBinary(chunk)
            }
          })()
        }
        expect(method).toBe('WatchAuthoringState')
        return (async function* () {
          yield WorkspaceAuthoringState.toBinary(
            WorkspaceAuthoringState.create({
              workspaceKey: 'os/workspace/qemu',
              committedRevision: 1n,
              activeDraftRevision: 2n,
            }),
          )
        })()
      },
    })

    let service: WorkspaceAuthoringService | null = null
    function Capture() {
      service = use(OSAuthoringContext)
      return null
    }

    render(
      <OSAuthoringProvider space={transport.space}>
        <Capture />
      </OSAuthoringProvider>,
    )
    expect(service).not.toBeNull()
    const svc = service!

    // Denied host path surfaces clearly to client.
    await expect(
      svc.ImportProject({
        workspaceKey: 'os/workspace/qemu',
        sourceRoot: '/home/core/skiffos',
      }),
    ).rejects.toThrow(/host filesystem paths are forbidden/)

    // Pinned import -> streamed lossless catalog -> resolve -> stale -> save -> watch.
    const imported = await svc.ImportProject({
      workspaceKey: 'os/workspace/qemu',
      sourceRoot: 'os/sources/skiffos@deadbeef',
    })
    expect(imported.state?.workspace?.skiffosSourceKey).toBe(
      'os/sources/skiffos',
    )

    const cat = await svc.GetCatalog({
      workspaceKey: 'os/workspace/qemu',
      domain: KconfigDomain.LINUX,
    })
    expect(cat.catalog?.catalogDigest).toBe('linux-7.3.9-full-digest')
    expect(cat.catalog?.menus?.[0]?.menuPath).toEqual(['Networking support'])
    expect(cat.catalog?.menus?.[0]?.sourceFile).toBe('net/Kconfig')
    expect(cat.catalog?.symbols?.[0]?.name).toBe('CONFIG_WIREGUARD')
    expect(cat.catalog?.symbols?.[0]?.help).toContain('preserved losslessly')
    expect(cat.catalog?.symbols?.[0]?.menuPath).toEqual([
      'Device Drivers',
      'Network device support',
      'WireGuard',
    ])
    expect(cat.catalog?.symbols?.[0]?.sourceFile).toBe('drivers/net/Kconfig')
    expect(cat.catalog?.symbols?.[0]?.sourceLine).toBe(118)
    expect(cat.catalog?.symbols?.[0]?.prerequisites?.[0]?.symbolName).toBe(
      'CONFIG_NET',
    )
    expect(transport.calls.some((c) => c.method === 'StreamCatalog')).toBe(true)
    expect(transport.calls.some((c) => c.method === 'GetCatalog')).toBe(false)

    const resolved = await svc.ResolveDraft({
      workspaceKey: 'os/workspace/qemu',
      draftRevision: 2n,
      baseCommittedRevision: 0n,
    })
    expect(resolved.solveState?.state?.case).toBe('resolved')

    const stale = await svc.ResolveDraft({
      workspaceKey: 'os/workspace/qemu',
      draftRevision: 1n,
      baseCommittedRevision: 0n,
    })
    expect(stale.solveState?.state?.case).toBe('stale')

    const saved = await svc.SaveDraft({
      workspaceKey: 'os/workspace/qemu',
      draftRevision: 2n,
      expectedCommittedRevision: 0n,
    })
    expect(saved.saved).toBe(true)
    expect(saved.state?.committedRevision).toBe(1n)

    const watched: WorkspaceAuthoringState[] = []
    for await (const snap of svc.WatchAuthoringState({
      workspaceKey: 'os/workspace/qemu',
    })) {
      watched.push(snap)
    }
    expect(watched).toHaveLength(1)
    expect(watched[0]?.committedRevision).toBe(1n)
  })

  it('rejects malformed, out-of-order, oversized, truncated, and tampered catalog streams', async () => {
    const sample = DomainCatalog.create({
      domain: KconfigDomain.BUILDROOT,
      catalogDigest: 'br-digest-1',
      symbols: [
        {
          name: 'BR2_PACKAGE_JQ',
          help: 'jq JSON processor '.repeat(16),
          effectiveValue: 'y',
        },
      ],
    })
    const valid = encodeCatalogChunks(sample, 80)
    expect(valid.length).toBeGreaterThanOrEqual(3)

    // Empty stream.
    await expect(reconstructCatalogStream(asyncFrom([]))).rejects.toThrow(
      /truncated stream/,
    )

    // Out-of-order chunk index.
    await expect(
      reconstructCatalogStream(asyncFrom([valid[1]!, valid[0]!])),
    ).rejects.toThrow(/out-of-order chunk index/)

    // Duplicate chunk index.
    await expect(
      reconstructCatalogStream(asyncFrom([valid[0]!, valid[0]!])),
    ).rejects.toThrow(/out-of-order chunk index/)

    // Truncated stream before EOF.
    await expect(
      reconstructCatalogStream(asyncFrom(valid.slice(0, -1))),
    ).rejects.toThrow(/truncated stream/)

    // Premature EOF on non-final chunk.
    await expect(
      reconstructCatalogStream(asyncFrom([{ ...valid[0]!, eof: true }])),
    ).rejects.toThrow(/eof=true, expected false/)

    // Trailing chunk after EOF.
    await expect(
      reconstructCatalogStream(
        asyncFrom([
          ...valid,
          { ...valid[valid.length - 1]!, chunkIndex: valid.length },
        ]),
      ),
    ).rejects.toThrow(/after eof/)

    // Oversized chunk payload (> 1 MiB).
    const hugeChunk = new Uint8Array(MAX_CATALOG_CHUNK_BYTES + 1)
    await expect(
      reconstructCatalogStream(
        asyncFrom([
          {
            chunkIndex: 0,
            totalChunks: 1,
            totalBytes: BigInt(hugeChunk.byteLength),
            payloadSha256: '0'.repeat(64),
            data: hugeChunk,
            eof: true,
          },
        ]),
      ),
    ).rejects.toThrow(/out of bounds/)

    // Oversized total_bytes (> 64 MiB).
    await expect(
      reconstructCatalogStream(
        asyncFrom([
          {
            ...valid[0]!,
            totalBytes: BigInt(MAX_CATALOG_TOTAL_BYTES + 1),
          },
        ]),
      ),
    ).rejects.toThrow(/total_bytes/)

    // Header mutated mid-stream.
    await expect(
      reconstructCatalogStream(
        asyncFrom([valid[0]!, { ...valid[1]!, catalogDigest: 'tampered' }]),
      ),
    ).rejects.toThrow(/catalog_digest changed mid-stream/)

    // SHA-256 mismatch.
    const corrupted = valid.map((c) => ({
      ...c,
      data: new Uint8Array(c.data!),
    }))
    corrupted[0]!.data[0] ^= 0xff
    await expect(
      reconstructCatalogStream(asyncFrom(corrupted)),
    ).rejects.toThrow(/payload sha256 mismatch/)

    // Catalog digest mismatch.
    const wrongDigest = valid.map((c) => ({
      ...c,
      catalogDigest: 'different-digest',
    }))
    await expect(
      reconstructCatalogStream(asyncFrom(wrongDigest)),
    ).rejects.toThrow(/catalog_digest mismatch/)
  })
})
